package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/expr"
	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
	"github.com/timeofmind/data-driven-framework-listeners/mailservice"
)

// An admin's login link: each admin signs in at an address of their own,
// /_dd/login?k=…, and nowhere else — the public sign-in page refuses an
// admin's account — so there is no page for a bot to find and try admin
// passwords at. The link is not a way in by itself: it leads to a sign-in
// page with the login fixed, which asks for the password; for someone with
// no account yet (an owner's first visit, an admin invited on the Admins
// page) it leads to sign-up with the login fixed, where they set one.
//
// A link is good for a number of days (30 unless told otherwise, at most a
// year) counted from the last sign-in through it: every sign-in renews it,
// and an admin who has not signed in for that long needs a new one, made on
// the Admins page by an admin of more authority (or by themselves while
// they are still signed in). A new link replaces the old. Only the hash of
// a link's key is kept (FrameworkAdminLink), so a link is shown once, when
// it is made, and mailed to the admin where the app has a mail listener —
// for which alone its address is held on the record, for linkHeld at most,
// in a class no page or API call can read.
//
// The operator's admin link (/_dd/admin?token=…, adminlink.go), minted with
// the server's token key, stays as the way in when nobody has a link yet:
// from the Admins page the owner then makes their own.

const (
	loginLinkPath = "/_dd/login"
	// The days a login link is good for after its last use.
	loginLinkDays    = 30
	loginLinkMaxDays = 365
)

func (a *App) loginLinks() *runtime.Handle { return a.Reg.MustClass("FrameworkAdminLink") }

// linkDays reads the days a new link should be good for.
func linkDays(s string) (int, error) {
	if strings.TrimSpace(s) == "" {
		return loginLinkDays, nil
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	if err != nil || n < 1 || n > loginLinkMaxDays {
		return 0, fmt.Errorf("A link is good for 1 to %d days after its last use.", loginLinkMaxDays)
	}
	return n, nil
}

// linkExpiry is when a link stops working: its days after its last use.
func linkExpiry(r *runtime.Record) time.Time {
	at := r.String("renewed_at")
	t, err := time.Parse(timeLayout, strings.Replace(at[:min(len(at), 19)], "T", " ", 1))
	if err != nil {
		return time.Time{}
	}
	return t.Add(time.Duration(r.Int("days")) * 24 * time.Hour)
}

// linkFor is the login link a login has, if any.
func (a *App) linkFor(ctx context.Context, login string) *runtime.Record {
	r, err := a.loginLinks().First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("login", login)}})
	if err != nil {
		return nil
	}
	return r
}

// linkState says, for the Admins page, how a login's link stands.
func (a *App) linkState(ctx context.Context, login string) string {
	r := a.linkFor(ctx, login)
	if r == nil {
		return "no link"
	}
	exp := linkExpiry(r)
	if time.Now().UTC().After(exp) {
		return "expired " + exp.Format("2006-01-02")
	}
	return fmt.Sprintf("good until %s (%d days after the last sign-in)", exp.Format("2006-01-02"), r.Int("days"))
}

// newLoginLink makes login a link good for days after each use, in place of
// any it had, and returns its address — the only time it can be told.
func (a *App) newLoginLink(rq *request, login string, days int, actor string) (string, error) {
	ctx := rq.ctx()
	h := a.loginLinks()
	if old := a.linkFor(ctx, login); old != nil {
		if err := h.Delete(ctx, old.ID()); err != nil {
			return "", err
		}
	}
	key := randomToken()
	link := a.publicBase(rq) + loginLinkPath + "?k=" + url.QueryEscape(key)
	rec := h.New(map[string]any{"login": login, "token_hash": tokenHash(key), "days": int64(days),
		"renewed_at": time.Now().UTC().Format(timeLayout), "made_by": actor})
	held := strings.Contains(login, "@") && a.linkRouteOpen()
	if held {
		// Held for the route that sends it to its admin, and only while a
		// listener is there to send it: forgotten linkHeld later, or when
		// they sign in through it if that is sooner. Without such a route the
		// address is never kept: it is shown once, to the admin who made it.
		rec.Values["link"] = link
	}
	if err := h.Save(ctx, rec); err != nil {
		return "", err
	}
	if held {
		id := rec.ID()
		time.AfterFunc(linkHeld, func() { a.forgetLink(context.Background(), id) })
	}
	return link, nil
}

// linkHeld is how long a link's address stays on its record for the route
// that mails it: long enough for the mail to be handed over and tried again
// a few times, and no longer. After it only the hash of the link's key is
// kept, as for a link that was never mailed.
const linkHeld = 15 * time.Minute

// forgetLink takes a link's address off its record.
func (a *App) forgetLink(ctx context.Context, id int64) {
	h := a.loginLinks()
	r, err := h.Load(ctx, id)
	if err != nil || r == nil || r.String("link") == "" {
		return
	}
	r.Values["link"] = nil
	if err := h.Save(ctx, r); err != nil {
		a.log.Error("a login link's address could not be forgotten", "login", r.String("login"), "error", err)
	}
}

// forgetOldLinks takes off its record every link address held longer than
// linkHeld: what a node that restarted meanwhile did not get to (its timers
// went with it). Called when the app starts and when the Admins page is opened.
func (a *App) forgetOldLinks(ctx context.Context) {
	recs, err := a.loginLinks().List(ctx, runtime.Query{})
	if err != nil {
		return
	}
	for _, r := range recs {
		if r.String("link") == "" {
			continue
		}
		made, err := time.Parse(timeLayout, r.String("renewed_at"))
		if err != nil || time.Since(made) > linkHeld {
			a.forgetLink(ctx, r.ID())
		}
	}
}

// dropLoginLink ends a login's link (an admin removed).
func (a *App) dropLoginLink(ctx context.Context, login string) {
	if old := a.linkFor(ctx, login); old != nil {
		a.loginLinks().Delete(ctx, old.ID())
	}
}

// renewLoginLink counts a link's days again from now: its admin signed in.
func (a *App) renewLoginLink(ctx context.Context, r *runtime.Record) {
	r.Values["renewed_at"] = time.Now().UTC().Format(timeLayout)
	r.Values["link"] = nil // it has reached its admin: only its hash is kept from here on
	if err := a.loginLinks().Save(ctx, r); err != nil {
		a.log.Error("a login link could not be renewed", "login", r.String("login"), "error", err)
	}
}

// publicBase is the site's public address, base path included: the server's
// base_url, or the request's own when it names none.
func (a *App) publicBase(rq *request) string {
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if base == "" {
		scheme := "http"
		if rq.r.TLS != nil || strings.EqualFold(rq.r.Header.Get("X-Forwarded-Proto"), "https") {
			scheme = "https"
		}
		base = scheme + "://" + rq.r.Host
	}
	if a.cfg.BasePath != "" && !strings.HasSuffix(base, a.cfg.BasePath) {
		base += a.cfg.BasePath
	}
	return base
}

// adminHome is the first section of the admin area p's authority reaches.
func (a *App) adminHome(p *runtime.Principal) string {
	for _, s := range a.sections {
		if p.AdminAllowed(s.Level) {
			return a.url(s.URL)
		}
	}
	return a.url("/")
}

// adminLinkRoute gives the admins' sign-in links (FrameworkAdminLink, a
// class of every app's model) a route to the app's mail listener — the
// first, by name, of the routing's listeners that send mail (smtp, mail,
// mailservice) — unless
// the routing has one for the class: a link made with its address (a login
// that is one) is mailed to its admin as any record is that flows to mail.
// The server sends nothing itself; an application that wants the link sent
// another way, or worded otherwise, routes the class itself.
func adminLinkRoute(rt *routing.Routing, app string) error {
	if rt == nil {
		return nil
	}
	if _, own := rt.Routes[adminLinkClass]; own {
		return nil
	}
	mail := mailListener(rt)
	if mail == "" {
		return nil
	}
	app = strings.NewReplacer("{{", "", "}}", "").Replace(strings.Join(strings.Fields(app), " "))
	d := routing.Destination{Listener: mail, When: "link != null", On: map[listener.Kind]bool{listener.Create: true},
		Give: map[string]any{
			"to":      "{{.record.login}}",
			"subject": "Your admin sign-in link for " + app,
			"body": "You are an admin of " + app + `. This is your personal sign-in page for its admin area:

{{.record.link}}

It asks for your password; the first time, it lets you set one. Admins cannot sign in at the public sign-in page, only here.

The link stays good for {{.record.days}} days after each time you sign in through it. If you do not sign in for {{.record.days}} days it expires, and another admin can make you a new one. Keep it to yourself.
`}}
	var err error
	if d.Expr, err = expr.Parse(d.When); err != nil {
		return err
	}
	r := routing.Route{}
	if def, ok := rt.Routes["default"]; ok {
		r.Source = def.Source
		r.FlowsTo = append(r.FlowsTo, def.FlowsTo...)
	}
	r.FlowsTo = append(r.FlowsTo, d)
	if rt.Routes == nil {
		rt.Routes = map[string]routing.Route{}
	}
	rt.Routes[adminLinkClass] = r
	return nil
}

// adminLinkClass is the class of the admins' sign-in links.
const adminLinkClass = "FrameworkAdminLink"

// mailListener names the routing's mail listener: the first, by name, of
// its listeners of type smtp, mail or mailservice (mail through a service's
// API: it takes the same fields), "" when it has none.
func mailListener(rt *routing.Routing) string {
	var names []string
	for name, cfg := range rt.Listeners {
		if cfg.Type == "smtp" || cfg.Type == "mail" || cfg.Type == mailservice.Type {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return ""
	}
	return names[0]
}

// linkMailed reports whether a link just made is on its way to its admin:
// its record holds the address, and the class flows to a listener that is
// open. Otherwise the link is only shown to the admin who made it.
func (a *App) linkMailed(r *runtime.Record) bool {
	return r != nil && r.String("link") != "" && a.linkRouteOpen()
}

// linkRouteOpen reports whether a link's address would be sent: the class
// flows to a listener that is open.
func (a *App) linkRouteOpen() bool {
	if a.Reg.Routing == nil {
		return false
	}
	rt, _ := a.Reg.Routing.RouteFor(adminLinkClass)
	for _, d := range rt.FlowsTo {
		if d.Listener != rt.Source && a.outletOpen(d.Listener) {
			return true
		}
	}
	return false
}

// adminLogin serves an admin's own sign-in page, /_dd/login?k=….
func (a *App) adminLogin(rq *request) error {
	if a.auth == nil {
		return errStatus(http.StatusNotFound, "This app has no accounts.")
	}
	ctx := rq.ctx()
	gone := errStatus(http.StatusForbidden, "This sign-in link is not valid, or it has expired: a link is good for a number of days after the last sign-in through it. Ask an admin for a new one.")
	key := rq.r.URL.Query().Get("k")
	if key == "" {
		return gone
	}
	if a.rateLimited(rq, "admin-login", 30, 15*time.Minute) {
		return errStatus(http.StatusTooManyRequests, "Too many attempts. Please wait a few minutes.")
	}
	link, err := a.loginLinks().First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("token_hash", tokenHash(key))}})
	if err != nil || time.Now().UTC().After(linkExpiry(link)) {
		return gone
	}
	login := link.String("login")
	au := a.auth.Class.Auth
	owner, inv := a.admins[login], a.invited(ctx, login)
	acc, err := a.auth.First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq(au.Login, login)}})
	switch {
	case errors.Is(err, runtime.ErrNotFound):
		// No account yet: sign-up with the login fixed, where the password is set.
		if !owner && inv == nil {
			return gone
		}
		tok := a.signer.Sign(ux.Claims{Admin: login, Exp: time.Now().Add(AdminLinkTTL).Unix()})
		q := url.Values{au.Login: {login}, "_admin": {tok}, "next": {a.adminsPath}}
		http.Redirect(rq.w, rq.r, a.url("/signup")+"?"+q.Encode(), http.StatusSeeOther)
		return nil
	case err != nil:
		return err
	case inv != nil && !owner:
		// Invited, and an account with the login has been made since by
		// someone: the link proves nothing about who holds that account.
		return errStatus(http.StatusForbidden, "An account with this login was created after the invitation was made. Ask an admin to add you again.")
	}
	p := a.principal(acc)
	if !p.Admin {
		return gone
	}
	msg := ""
	if rq.r.Method == http.MethodPost {
		if a.rateLimited(rq, "login", 10, 15*time.Minute) {
			return errStatus(http.StatusTooManyRequests, "Too many sign-in attempts. Please wait a few minutes.")
		}
		rec, err := a.Reg.Authenticate(ctx, login, rq.r.PostFormValue("password"))
		switch {
		case err == nil:
			if err := a.startSession(rq, rec.ID(), true); err != nil {
				return err
			}
			a.renewLoginLink(ctx, link)
			a.log.Info("admin signed in through their login link", "login", login, "id", rec.ID())
			next := safeNext(rq.r.FormValue("next"), a.cfg.BasePath)
			if next == "" {
				next = a.adminHome(p)
			}
			http.Redirect(rq.w, rq.r, next, http.StatusSeeOther)
			return nil
		case !errors.Is(err, runtime.ErrBadCredentials):
			return err
		}
		msg = "That password is not this account's."
	}
	days := link.Int("days")
	a.site.Render(a.webRequest(rq), "login", "Admin sign-in", map[string]any{
		"Title": "Admin sign-in", "Message": msg, "Login": login, "Fixed": true,
		"LoginLabel": a.auth.Class.Slot(au.Login).EffectiveLabel(), "Next": safeNext(rq.r.FormValue("next"), a.cfg.BasePath),
		"Action": a.url(loginLinkPath) + "?k=" + url.QueryEscape(key),
		"Note":   fmt.Sprintf("This is your own sign-in page for the admin area. The link to it stays good for %d days after each time you sign in here; if you do not sign in for %d days it expires and an admin makes you a new one.", days, days)})
	return nil
}
