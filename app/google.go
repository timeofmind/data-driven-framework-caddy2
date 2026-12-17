package app

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/timeofmind/data-driven-framework-go/layer/flow"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	webux "github.com/timeofmind/data-driven-framework-go/web-ux"
	"github.com/timeofmind/data-driven-framework-listeners/google"
)

// Stats → Google: the site's Google Analytics tag and, with a Google account
// connected, its Analytics and Search Console figures (the framework's
// docs/google-site-services.md).
//
// The page is there when the routing names a google listener: no class is
// routed to it, and its settings are what the page keeps — stored sealed
// like Service Configuration's, and read by every node (watchSettings). The
// tag is the site's own script (web-ux's analytics.js) on the pages
// analyticsFor says, with the page policy opened to Google's hosts only
// while it is on. Everything asked of Google is one question to the
// listener (Registry.Ask) with an action its package documents; the server
// reads the reply and keeps nothing of it but the settings it chose.
//
// Every admin sees the page and its figures. Connecting, the settings and
// disconnecting ask for Service Configuration's authority.

const (
	googlePath         = "/admin/stats/google"
	googlePathTaken    = "/admin/_stats/google" // when the app has its own page there
	googleConnectPath  = "/_dd/google/connect"
	googleCallbackPath = "/_dd/google/callback"
	googleFiguresPath  = "/_dd/google/figures"
	googleCookie       = "dd_google"
	googleTTL          = 10 * time.Minute
)

var (
	// googleFiguresFor is how long a node keeps an answer of Google's, so a
	// page opened again does not spend its quota.
	googleFiguresFor = time.Hour
	// googleVerifyEvery and googleVerifyTries are how the server asks again
	// while a proof spreads: every ten minutes for an hour.
	googleVerifyEvery = 10 * time.Minute
	googleVerifyTries = 6
)

// googleDefaultName is the name of the google listener the handler adds.
const googleDefaultName = "google"

// googleRoute gives a live app's routing a google listener unless it names
// one of its own: Stats → Google is every live app's, there to be set up
// from its page. Its site is the app's public address. A staging copy is
// given none, so a preview never counts into the live site's figures.
func googleRoute(rt *routing.Routing, cfg Config) {
	if rt == nil || cfg.Staging != "" || googleListenerIn(rt) != "" {
		return
	}
	name := googleDefaultName
	if _, taken := rt.Listeners[name]; taken {
		name = "dd_google" // the app has a listener of another type by that name
	}
	if rt.Listeners == nil {
		rt.Listeners = map[string]flow.Config{}
	}
	settings := map[string]string{}
	if site := strings.TrimSpace(cfg.BaseURL); site != "" {
		settings["site"] = site
	}
	rt.Listeners[name] = flow.Config{Name: name, Type: googleType, Settings: settings}
}

// googleListenerName is the routing's google listener: the one named google,
// else the first by name. "": the app has none, and no Google page.
func googleListenerName(reg *runtime.Registry) string {
	return googleListenerIn(reg.Routing)
}

func googleListenerIn(rt *routing.Routing) string {
	if rt == nil {
		return ""
	}
	var names []string
	for name, cfg := range rt.Listeners {
		if cfg.Type == googleType {
			if name == "google" {
				return name
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// googleState is what this node holds of Google: the answers it keeps for an
// hour, and how the last try at Search Console went (kept stored, as
// googleSearchSettings, so that every node says the same).
type googleState struct {
	mu      sync.Mutex
	figures map[string]googleKept
	search  googleSearch
	trying  bool // a verification is being tried again as its proof spreads
}

type googleKept struct {
	at  time.Time
	out map[string]any
}

// googleSearch is how the site stands with Search Console, as this node last
// saw it. State: "" (nothing tried), "waiting" (the proof is placed, Google
// does not see it yet) or "failed".
type googleSearch struct {
	State, Detail, Method, Proof string
}

func (a *App) googleSettings() map[string]string {
	if a.googleName == "" {
		return nil
	}
	return a.Reg.Settings(a.googleName)
}

// googleClient is the OAuth client an account is connected with: the
// hosting's, given in the node's environment, else the owner's own from the
// page. hosted says which.
func (a *App) googleClient(s map[string]string) (id, secret string, hosted bool) {
	if a.cfg.GoogleClientID != "" && a.cfg.GoogleClientSecret != "" {
		return a.cfg.GoogleClientID, a.cfg.GoogleClientSecret, true
	}
	return s["client_id"], s["client_secret"], false
}

// askGoogle puts one question to the listener. The hosting's client is given
// with the question: it is the program's, and no stored setting.
func (a *App) askGoogle(ctx context.Context, fields map[string]any) (flow.Reply, error) {
	if a.googleName == "" {
		return nil, errors.New("the app has no google listener")
	}
	if err := a.Reg.Unconfigured(a.googleName); err != nil {
		return nil, err
	}
	if id, secret, hosted := a.googleClient(a.googleSettings()); hosted {
		fields["client_id"], fields["client_secret"] = id, secret
	}
	return a.Reg.Ask(ctx, a.googleName, fields)
}

// googleSecret is whether a setting is kept sealed.
func googleSecret(setting string) bool {
	return setting == "refresh_token" || setting == "client_secret"
}

// setGoogle keeps settings of the listener ("" forgets one) and opens it
// again with them; the app's other nodes learn of it as they do of any
// stored setting.
func (a *App) setGoogle(ctx context.Context, by int64, set map[string]string) error {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	// a stored write reaches the database through the change log, so a read
	// of it straight after may not see it yet: the reopen takes this save's
	// own changes over what it reads (as the Service Configuration page does)
	changed := map[string]*string{}
	for k, v := range set {
		var err error
		if v == "" {
			err = a.forgetSetting(ctx, a.googleName, k)
			changed[k] = nil
		} else {
			err = a.storeSetting(ctx, by, a.googleName, k, v, googleSecret(k))
			v := v
			changed[k] = &v
		}
		if err != nil {
			return err
		}
	}
	values, _ := storedSettingsFrom(ctx, a.Reg, a.cfg.TokenKey, a.log, true)
	if err := a.reopen(ctx, a.googleName, withChanges(values[a.googleName], changed)); err != nil {
		return fmt.Errorf("Google's settings were kept, but do not open: %w", err)
	}
	a.google.mu.Lock()
	a.google.figures = map[string]googleKept{} // what was kept was the old settings'
	a.google.mu.Unlock()
	return nil
}

// googleWhy is why Google could not be asked, for an admin to read.
func (a *App) googleWhy(err error) string {
	if f := flow.FailureOf(err); f != nil && f.Cause == flow.Unauthorized {
		return "Google no longer honours the connection, or none is made. Connect Google again; the tag keeps counting meanwhile."
	}
	return a.redactFor(a.googleName, err.Error())
}

// ---- The tag ----

// googleTag is the tag as the settings say it: the measurement ID ("" for
// no tag) and how visitors are asked.
func googleTag(s map[string]string) (id, consent string) {
	id = s["measurement_id"]
	if !google.MeasurementID(id) || s["tag"] == "off" {
		return "", ""
	}
	switch consent = s["consent"]; consent {
	case "regional", "none":
	default:
		consent = "ask"
	}
	return id, consent
}

// consentRegions is where a visitor must agree before analytics storage is
// used: the EEA, the United Kingdom and Switzerland.
var consentRegions = func() map[string]bool {
	m := map[string]bool{}
	for _, c := range strings.Fields("AT BE BG HR CY CZ DK EE FI FR DE GR HU IE IT LV LT LU MT NL PL PT RO SK SI ES SE IS LI NO GB CH") {
		m[c] = true
	}
	return m
}()

// visitorCountry is the country an edge in front of the server says the
// visitor is in ("": none says).
func visitorCountry(r *http.Request) string {
	for _, h := range []string{"CF-IPCountry", "X-Country-Code"} {
		if c := strings.ToUpper(strings.TrimSpace(r.Header.Get(h))); len(c) == 2 && c != "XX" {
			return c
		}
	}
	return ""
}

// analyticsFor is the tag of a page drawn for a request: none on a staging
// copy, in the admin area, under /_dd, or for a signed-in admin unless the
// owner counts them.
func (a *App) analyticsFor(wr *webux.Request) *webux.Analytics {
	if a.googleName == "" || a.cfg.Staging != "" {
		return nil
	}
	s := a.googleSettings()
	id, consent := googleTag(s)
	if id == "" {
		return nil
	}
	path := strings.TrimPrefix(wr.R.URL.Path, a.cfg.BasePath)
	if path == "/admin" || strings.HasPrefix(path, "/admin/") || strings.HasPrefix(path, "/_dd/") {
		return nil
	}
	if wr.Viewer != nil && wr.Viewer.Admin && s["track_admins"] != "yes" {
		return nil
	}
	an := &webux.Analytics{ID: id, Consent: consent, Bar: consent == "ask"}
	if consent == "regional" {
		// asked where consent is the law; a visitor no edge places is asked too
		c := visitorCountry(wr.R)
		an.Bar = c == "" || consentRegions[c]
	}
	if a.privacyAt != "" {
		an.Privacy = a.url(a.privacyAt)
	}
	return an
}

// headMeta is the home page's proof to Google that the site is its owner's,
// where the site is verified by a meta tag.
func (a *App) headMeta(wr *webux.Request) [][2]string {
	if a.googleName == "" {
		return nil
	}
	if p := strings.TrimPrefix(wr.R.URL.Path, a.cfg.BasePath); p != "" && p != "/" {
		return nil
	}
	if v := a.googleSettings()["site_verification"]; v != "" {
		return [][2]string{{"google-site-verification", v}}
	}
	return nil
}

const (
	googleTagHost   = "https://www.googletagmanager.com"
	googleDataHosts = "https://*.google-analytics.com https://*.analytics.google.com https://*.googletagmanager.com"
)

// withGoogleTag opens a page policy to the tag: Google's script, and where
// it sends what it counts.
func withGoogleTag(csp string) string {
	parts := strings.Split(csp, "; ")
	connect := false
	for i, p := range parts {
		switch {
		case strings.HasPrefix(p, "script-src "):
			parts[i] = p + " " + googleTagHost
		case strings.HasPrefix(p, "img-src "):
			parts[i] = p + " " + googleDataHosts
		case strings.HasPrefix(p, "connect-src "):
			parts[i], connect = p+" "+googleDataHosts, true
		}
	}
	if !connect {
		parts = append(parts, "connect-src 'self' "+googleDataHosts)
	}
	return strings.Join(parts, "; ")
}

// googleTagOn is whether the tag is on some page: the policy is opened then.
func (a *App) googleTagOn() bool {
	if a.googleName == "" || a.cfg.Staging != "" {
		return false
	}
	id, _ := googleTag(a.googleSettings())
	return id != ""
}

// ---- The page ----

type googleProp struct {
	Value, Label string // properties/1|G-ABC, and what the choice is called
	Chosen       bool
}

type googlePage struct {
	Action, Message, Error string
	// At is the part of the page the message or error is about (the op that
	// made it: property, create, search), shown there instead of at the top.
	At      string
	Manage  bool // may connect, change the settings, disconnect
	Staging bool
	Site    string

	MeasurementID      string
	TagOff             bool
	Consent            string
	TrackAdmins        bool
	Privacy            string
	Hosts              string // what the page policy is opened to while the tag is on
	Connected          bool
	Account            string
	Hosted             bool // the OAuth client is the hosting's
	ClientID           string
	HasSecret          bool
	Callback           string
	ConnectURL         string
	Property           string
	Choosing           bool
	Properties         []googleProp
	Accounts           []googleProp
	PropertiesError    string
	SearchProperty     string
	Search             googleSearch
	SearchWant, Method string
	// DNSSetup is where the site's domain is set up at Cloudflare, when the
	// DNS page does not keep it yet: Search Console then has the site's one
	// address, where with the zone it would have the whole domain.
	DNSSetup, Domain string
	Figures          map[string]any // the google-figures component's data; nil: nothing to draw yet
}

// googleAt is the part of the page an op's answer is shown in: its own
// section for choosing a property and for Search Console, else the top.
func googleAt(op string) string {
	switch op {
	case "property", "create":
		return "analytics"
	case "search":
		return "search"
	}
	return ""
}

func (a *App) googleManage(rq *request) bool {
	return rq.p != nil && rq.p.AdminAllowed(a.sectionLevel(servicesPath))
}

func (a *App) googleCallback(rq *request) string { return a.publicBase(rq) + googleCallbackPath }

// googleRelayed is whether Google sends the owner back through the hosting's
// relay: only with the hosting's client, and only when the node is given both
// the relay's address and its key.
func (a *App) googleRelayed() bool {
	_, _, hosted := a.googleClient(a.googleSettings())
	return hosted && a.cfg.GoogleRedirect != "" && a.cfg.GoogleRelayKey != ""
}

// googleRedirect is the redirect_uri Google is given, at the consent and at
// the code's exchange alike: the relay's, else the app's own callback.
func (a *App) googleRedirect(rq *request) string {
	if a.googleRelayed() {
		return a.cfg.GoogleRedirect
	}
	return a.googleCallback(rq)
}

// RelayState is the state a relay can send a browser on with: a random part,
// where to send it (base64url, unpadded) and an HMAC-SHA256 of the two with
// the relay's key (base64url, unpadded), joined by dots. The relay checks the
// HMAC, and sends the browser to the address with Google's query as it came.
func RelayState(key, random, target string) string {
	t := base64.RawURLEncoding.EncodeToString([]byte(target))
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(random + "." + t))
	return random + "." + t + "." + base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

// RelayTarget is where a relay's state says to send the browser, if its HMAC
// is the key's.
func RelayTarget(key, state string) (string, bool) {
	parts := strings.Split(state, ".")
	if len(parts) != 3 || key == "" {
		return "", false
	}
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(parts[0] + "." + parts[1]))
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(sig, m.Sum(nil)) {
		return "", false
	}
	t, err := base64.RawURLEncoding.DecodeString(parts[1])
	return string(t), err == nil
}

func (a *App) googleAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.googlePath); !ok {
		return err
	}
	ctx := rq.ctx()
	pg := &googlePage{Action: a.url(a.googlePath), Manage: a.googleManage(rq), Staging: a.cfg.Staging != "", Hosts: googleTagHost + " " + googleDataHosts}
	q := rq.r.URL.Query()
	if rq.r.Method == http.MethodPost {
		if !pg.Manage {
			return errForbidden
		}
		msg, err := a.saveGoogle(rq)
		op := googleAt(rq.r.PostFormValue("op"))
		var he *httpError
		switch {
		case errors.As(err, &he):
			return err
		case err != nil:
			pg.Error, pg.At = err.Error(), op
		default:
			at := ""
			if op != "" {
				at = "&at=" + op + "#google-" + op
			}
			http.Redirect(rq.w, rq.r, a.url(a.googlePath)+"?done="+url.QueryEscape(msg)+at, http.StatusSeeOther)
			return nil
		}
	} else if done := q.Get("done"); done != "" {
		pg.Message, pg.At = done, googleAt(q.Get("at"))
	} else if failed := q.Get("failed"); failed != "" {
		pg.Error = failed
	}
	s := a.googleSettings()
	pg.Site, pg.MeasurementID, pg.TagOff = s["site"], s["measurement_id"], s["tag"] == "off"
	pg.TrackAdmins = s["track_admins"] == "yes"
	if pg.Consent = s["consent"]; pg.Consent == "" {
		pg.Consent = "ask"
	}
	if a.privacyAt != "" {
		pg.Privacy = a.url(a.privacyAt)
	}
	id, secret, hosted := a.googleClient(s)
	pg.Hosted, pg.Callback = hosted, a.googleCallback(rq)
	if !hosted {
		pg.ClientID, pg.HasSecret = id, secret != ""
	}
	if id != "" && secret != "" {
		pg.ConnectURL = a.url(googleConnectPath)
	}
	if method, _, want := a.googleSearchWant(s); method == "META" && a.dnsPath != "" && !pg.Staging {
		pg.DNSSetup, pg.Domain, pg.SearchWant = a.url(a.dnsPath), google.Domain(s["site"]), want
	}
	pg.Connected, pg.Account = s["refresh_token"] != "", s["account_email"]
	pg.Property, pg.SearchProperty = s["property"], s["search_property"]
	if pg.Connected {
		a.google.mu.Lock()
		pg.Search = a.google.search
		a.google.mu.Unlock()
		pg.Method, _, pg.SearchWant = a.googleSearchWant(s)
		if pg.Manage && (pg.Property == "" || q.Get("choose") != "") {
			pg.Choosing = true
			props, accounts, err := a.googleProperties(ctx)
			if err != nil {
				pg.PropertiesError = a.googleWhy(err)
			}
			for _, p := range props {
				for _, st := range p.Streams {
					label := p.Name + " · " + st.MeasurementID
					if st.URL != "" {
						label += " · " + st.URL
					}
					pg.Properties = append(pg.Properties, googleProp{Value: p.Property + "|" + st.MeasurementID, Label: label,
						Chosen: p.Property == pg.Property && st.MeasurementID == pg.MeasurementID})
				}
			}
			for _, ac := range accounts {
				pg.Accounts = append(pg.Accounts, googleProp{Value: ac["account"], Label: ac["name"]})
			}
		}
		if pg.Property != "" || pg.SearchProperty != "" {
			pg.Figures = map[string]any{"url": a.url(googleFiguresPath), "days": 28}
		}
	}
	a.site.Render(a.webRequest(rq), "google", "Google", pg)
	return nil
}

// googleProperties is the connected account's GA4 properties and the
// accounts one may be made in.
func (a *App) googleProperties(ctx context.Context) ([]google.Property, []map[string]string, error) {
	reply, err := a.askGoogle(ctx, map[string]any{"action": "list_properties"})
	if err != nil {
		return nil, nil, err
	}
	var props []google.Property
	var accounts []map[string]string
	if b, err := json.Marshal(reply["properties"]); err == nil {
		json.Unmarshal(b, &props)
	}
	if b, err := json.Marshal(reply["accounts"]); err == nil {
		json.Unmarshal(b, &accounts)
	}
	return props, accounts, nil
}

// saveGoogle does what a form of the page asks.
func (a *App) saveGoogle(rq *request) (string, error) {
	ctx := rq.ctx()
	f := rq.r.PostForm
	by := rq.p.ID
	s := a.googleSettings()
	switch f.Get("op") {
	case "tag":
		id := strings.ToUpper(strings.TrimSpace(f.Get("measurement_id")))
		if id != "" && !google.MeasurementID(id) {
			return "", errors.New("A measurement ID is written G- and then letters and digits (G-XXXXXXXXXX). Google Analytics shows it under Admin → Data streams.")
		}
		set := map[string]string{"measurement_id": id, "tag": "", "consent": "", "track_admins": ""}
		if f.Get("tag") == "off" {
			set["tag"] = "off"
		}
		switch c := f.Get("consent"); c {
		case "regional", "none":
			set["consent"] = c
		case "ask", "":
			set["consent"] = "ask"
		default:
			return "", errStatus(http.StatusBadRequest, "No such way of asking")
		}
		if f.Get("track_admins") == "yes" {
			set["track_admins"] = "yes"
		}
		if err := a.setGoogle(ctx, by, set); err != nil {
			return "", err
		}
		a.log.Info("the Google tag's settings were changed", "by", by, "measurement_id", id, "tag", set["tag"], "consent", set["consent"])
		switch {
		case id == "":
			return "Saved. There is no tag on the pages: it needs a measurement ID.", nil
		case set["tag"] == "off":
			return "Saved. The tag is off.", nil
		}
		return "Saved. The tag for " + id + " is on the site's pages.", nil
	case "client":
		if _, _, hosted := a.googleClient(s); hosted {
			return "", errStatus(http.StatusBadRequest, "The hosting gives the client")
		}
		id, secret := strings.TrimSpace(f.Get("client_id")), strings.TrimSpace(f.Get("client_secret"))
		if len(id) > 300 || len(secret) > 500 {
			return "", errors.New("That client ID or secret is too long to be one.")
		}
		set := map[string]string{"client_id": id}
		if secret != "" || id == "" {
			set["client_secret"] = secret
		}
		if err := a.setGoogle(ctx, by, set); err != nil {
			return "", err
		}
		a.log.Info("the Google OAuth client was changed", "by", by)
		return "Saved the client. Now connect Google.", nil
	case "property":
		prop, id, ok := strings.Cut(f.Get("property"), "|")
		if !ok || !strings.HasPrefix(prop, "properties/") || !google.MeasurementID(id) {
			return "", errors.New("Choose one of the account's properties.")
		}
		if err := a.setGoogle(ctx, by, map[string]string{"property": prop, "measurement_id": id}); err != nil {
			return "", err
		}
		a.log.Info("the Google Analytics property was chosen", "by", by, "property", prop, "measurement_id", id)
		return "Chosen. The tag for " + id + " is on the site's pages, and its figures are shown here.", nil
	case "create":
		account := f.Get("account")
		if !strings.HasPrefix(account, "accounts/") {
			return "", errors.New("Choose the Analytics account to make the property in.")
		}
		reply, err := a.askGoogle(ctx, map[string]any{"action": "create_property", "account": account, "name": a.man.Name,
			"time_zone": a.man.Timezone, "currency": a.man.Currency, "url": s["site"]})
		if err != nil {
			return "", errors.New("Google did not make the property: " + a.googleWhy(err))
		}
		prop, id := replyText(reply["property"]), replyText(reply["measurement_id"])
		if err := a.setGoogle(ctx, by, map[string]string{"property": prop, "measurement_id": id}); err != nil {
			return "", err
		}
		a.log.Info("a Google Analytics property was made", "by", by, "property", prop, "measurement_id", id)
		return "Made the property " + a.man.Name + ". The tag for " + id + " is on the site's pages.", nil
	case "search":
		if s["refresh_token"] == "" {
			return "", errors.New("Connect Google first.")
		}
		st := a.googleVerifySoon(ctx, by)
		switch st.State {
		case "failed":
			return "", errors.New(st.Detail)
		case "waiting":
			go a.googleKeepVerifying(by)
			return "The proof is in place. Google does not see it yet; the server asks again every ten minutes for an hour.", nil
		}
		return "Verified. The site is in the account's Search Console.", nil
	case "disconnect":
		if s["refresh_token"] != "" {
			if _, err := a.askGoogle(ctx, map[string]any{"action": "revoke"}); err != nil {
				// the grant is forgotten here whatever Google says: the owner can end it in their Google account too
				a.log.Warn("the Google grant could not be revoked at Google; it is forgotten here", "error", a.googleWhy(err))
			}
		}
		if err := a.setGoogle(ctx, by, map[string]string{"refresh_token": "", "account_email": "", "search_property": "", "property": ""}); err != nil {
			return "", err
		}
		a.googleSearchSet(ctx, by, googleSearch{})
		a.log.Info("the Google account was disconnected", "by", by)
		return "Disconnected. The tag keeps counting; the figures are no longer shown here.", nil
	}
	return "", errStatus(http.StatusBadRequest, "No such action")
}

// ---- Connecting ----

type googlePending struct {
	State, Verifier string
	Exp             int64
}

func (a *App) setGoogleCookie(rq *request, value string, age int) {
	http.SetCookie(rq.w, a.cookie(&http.Cookie{Name: googleCookie, Value: value, Path: a.cookiePath(), HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: age}))
}

// googleConnect sends an admin's browser to Google's consent: the same flow
// and the same kind of state cookie as a sign-in provider's (signin.go),
// with Google's Analytics and Search Console scopes and a lasting grant.
func (a *App) googleConnect(rq *request) error {
	if err := a.asksAllowed(rq, a.googlePath); err != nil {
		return err
	}
	if !a.googleManage(rq) {
		return errForbidden
	}
	if rq.r.Method != http.MethodGet {
		return errStatus(http.StatusMethodNotAllowed, "Use the button on the Google page")
	}
	id, secret, _ := a.googleClient(a.googleSettings())
	if id == "" || secret == "" {
		return errStatus(http.StatusConflict, "No Google OAuth client is set")
	}
	pend := googlePending{State: randomToken(), Verifier: randomToken(), Exp: time.Now().Add(googleTTL).Unix()}
	if a.googleRelayed() {
		pend.State = RelayState(a.cfg.GoogleRelayKey, pend.State, a.googleCallback(rq))
	}
	b, _ := json.Marshal(pend)
	sealed, err := seal(a.cfg.TokenKey, string(b))
	if err != nil {
		return err
	}
	a.setGoogleCookie(rq, sealed, int(googleTTL.Seconds()))
	challenge := sha256.Sum256([]byte(pend.Verifier))
	q := url.Values{"response_type": {"code"}, "client_id": {id}, "redirect_uri": {a.googleRedirect(rq)},
		"scope": {strings.Join(google.Scopes, " ")}, "state": {pend.State}, "access_type": {"offline"}, "prompt": {"consent"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"}}
	http.Redirect(rq.w, rq.r, google.AuthURL+"?"+q.Encode(), http.StatusSeeOther)
	return nil
}

// googleReturn is where Google sends the browser back: the code is exchanged
// for the grant, which is kept sealed with whose it is, and the listener
// opened again with it.
func (a *App) googleReturn(rq *request) error {
	if err := a.asksAllowed(rq, a.googlePath); err != nil {
		return err
	}
	if !a.googleManage(rq) {
		return errForbidden
	}
	back := func(why string) error {
		http.Redirect(rq.w, rq.r, a.url(a.googlePath)+"?failed="+url.QueryEscape(why), http.StatusSeeOther)
		return nil
	}
	again := "Connecting did not finish: it took too long, or was started in another browser. Please try again."
	c, err := rq.r.Cookie(googleCookie)
	if err != nil {
		return back(again)
	}
	a.setGoogleCookie(rq, "", -1) // one use
	plain, err := unseal(a.cfg.TokenKey, c.Value)
	if err != nil || !strings.HasPrefix(c.Value, sealedPrefix) {
		return back(again)
	}
	var pend googlePending
	q := rq.r.URL.Query()
	if json.Unmarshal([]byte(plain), &pend) != nil || time.Now().Unix() > pend.Exp ||
		subtle.ConstantTimeCompare([]byte(pend.State), []byte(q.Get("state"))) != 1 {
		return back(again)
	}
	if q.Get("error") != "" || q.Get("code") == "" {
		return back("Connecting Google was cancelled or refused. Nothing was changed.")
	}
	ctx := rq.ctx()
	reply, err := a.askGoogle(ctx, map[string]any{"action": "exchange", "code": q.Get("code"), "code_verifier": pend.Verifier, "redirect_uri": a.googleRedirect(rq)})
	if err != nil {
		a.log.Error("connecting Google failed", "error", a.googleWhy(err))
		return back("Connecting Google did not work: " + a.googleWhy(err))
	}
	token, email := replyText(reply["refresh_token"]), replyText(reply["account_email"])
	if token == "" {
		return back("Google gave no lasting grant. Please connect again and agree to every permission asked.")
	}
	if err := a.setGoogle(ctx, rq.p.ID, map[string]string{"refresh_token": token, "account_email": email}); err != nil {
		return back(err.Error())
	}
	a.log.Info("a Google account was connected", "by", rq.p.ID)
	// what follows by itself: the site's own stream chosen, the site verified
	go a.googleSetUp(rq.p.ID)
	msg := "Connected"
	if email != "" {
		msg += " as " + email
	}
	http.Redirect(rq.w, rq.r, a.url(a.googlePath)+"?done="+url.QueryEscape(msg+". Your Analytics property and Search Console are being set up; reload this page in a moment."), http.StatusSeeOther)
	return nil
}

// sameSite is whether a stream's address is the site's.
func sameSite(stream, site string) bool {
	return google.Domain(stream) != "" && google.Domain(stream) == google.Domain(site)
}

// googleSetUp does what follows a connection without being asked: the
// stream that is the site's own is chosen, where none is yet, and the site
// is verified for Search Console.
func (a *App) googleSetUp(by int64) {
	ctx, cancel := context.WithTimeout(a.bg, 2*time.Minute)
	defer cancel()
	s := a.googleSettings()
	if s["refresh_token"] == "" {
		return
	}
	if s["property"] == "" {
		props, _, err := a.googleProperties(ctx)
		if err != nil {
			a.log.Warn("Google: the account's properties could not be read", "error", a.googleWhy(err))
		}
	found:
		for _, p := range props {
			for _, st := range p.Streams {
				if (s["measurement_id"] != "" && st.MeasurementID == s["measurement_id"]) || (s["measurement_id"] == "" && sameSite(st.URL, s["site"])) {
					if err := a.setGoogle(ctx, by, map[string]string{"property": p.Property, "measurement_id": st.MeasurementID}); err != nil {
						a.log.Warn("Google: the site's property could not be kept", "error", err)
					} else {
						a.log.Info("Google: the site's own Analytics stream was chosen", "property", p.Property, "measurement_id", st.MeasurementID)
					}
					break found
				}
			}
		}
	}
	if st := a.googleVerifySoon(ctx, by); st.State == "waiting" {
		a.googleKeepVerifying(by)
	}
}

// ---- Search Console ----

// googleZone is the zone the DNS page keeps that the site's domain is in:
// its listener and its name ("": none, or its token does not work).
func (a *App) googleZone(host string) (name, zone string) {
	if a.dnsPath == "" || host == "" {
		return "", ""
	}
	z := strings.ToLower(strings.TrimSuffix(a.dnsReached(context.Background()), "."))
	if z == "" || (host != z && !strings.HasSuffix(host, "."+z)) {
		return "", ""
	}
	// the zone's listener: the dns package's, the first cloudflare by name
	var names []string
	for n, l := range a.Reg.Routing.Listeners {
		if l.Type == "cloudflare" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return "", ""
	}
	return names[0], z
}

// googleSearchWant is how the site is to be verified and the Search Console
// property it then is: a domain property proved by a TXT record where the
// DNS page keeps the zone, else the site's address proved by a meta tag on
// its home page.
func (a *App) googleSearchWant(s map[string]string) (method, identifier, property string) {
	site := strings.TrimSpace(s["site"])
	if site == "" {
		return "", "", ""
	}
	if _, zone := a.googleZone(google.Domain(site)); zone != "" {
		return "DNS_TXT", zone, "sc-domain:" + zone
	}
	if u, err := url.Parse(site); err == nil && u.Path == "" {
		site += "/"
	}
	return "META", site, site
}

// googleSearchSettings keeps how the last try at Search Console went, among
// the stored settings: every node of the app says the same, whichever tried.
const googleSearchSettings = "_google_search"

// googleSearchSet keeps how a try at Search Console went: on this node now,
// and stored, for the app's other nodes as the setting reaches them.
func (a *App) googleSearchSet(ctx context.Context, by int64, st googleSearch) googleSearch {
	a.google.mu.Lock()
	a.google.search = st
	a.google.mu.Unlock()
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	for k, v := range map[string]string{"state": st.State, "detail": st.Detail, "method": st.Method, "proof": st.Proof} {
		var err error
		if v == "" {
			err = a.forgetSetting(ctx, googleSearchSettings, k)
		} else {
			err = a.storeSetting(ctx, by, googleSearchSettings, k, v, false)
		}
		if err != nil {
			a.log.Warn("Google: how Search Console went could not be kept for the other nodes", "error", err)
			break
		}
	}
	return st
}

// setGoogleSearchValues is how Search Console went, as stored.
func (a *App) setGoogleSearchValues(v map[string]string) {
	a.google.mu.Lock()
	a.google.search = googleSearch{State: v["state"], Detail: v["detail"], Method: v["method"], Proof: v["proof"]}
	a.google.mu.Unlock()
}

// googleVerifyQuick and googleVerifyAgain: a proof just placed is asked about
// again a few times, a few seconds apart, before the answer is "waiting" (a
// zone's own servers have the record in seconds).
var (
	googleVerifyQuick = 2
	googleVerifyAgain = 5 * time.Second
)

// googleVerifySoon verifies, and asks again shortly while Google does not
// see the proof yet.
func (a *App) googleVerifySoon(ctx context.Context, by int64) googleSearch {
	st := a.googleVerify(ctx, by)
	for i := 0; i < googleVerifyQuick && st.State == "waiting"; i++ {
		select {
		case <-ctx.Done():
			return st
		case <-time.After(googleVerifyAgain):
		}
		st = a.googleVerify(ctx, by)
	}
	return st
}

// googleVerify proves the site to Google and adds it to the account's Search
// Console: the proof is asked for and put in place (a TXT record through the
// zone's listener, or the home page's meta tag), then Google is asked to
// look. It says how that went; "waiting" is a proof Google does not see yet.
func (a *App) googleVerify(ctx context.Context, by int64) googleSearch {
	s := a.googleSettings()
	method, identifier, property := a.googleSearchWant(s)
	if method == "" {
		return a.googleSearchSet(ctx, by, googleSearch{State: "failed", Detail: "The routing gives the site no address (the google listener's site), so there is nothing to verify yet."})
	}
	st := googleSearch{Method: method}
	fail := func(what string, err error) googleSearch {
		st.State, st.Detail = "failed", what+": "+a.googleWhy(err)
		a.log.Warn("Google: Search Console is not set up", "method", method, "error", st.Detail)
		return a.googleSearchSet(ctx, by, st)
	}
	reply, err := a.askGoogle(ctx, map[string]any{"action": "verify_token", "method": method, "identifier": identifier})
	if err != nil {
		return fail("Google gave no proof to place", err)
	}
	st.Proof = replyText(reply["token"])
	if method == "DNS_TXT" {
		// the proof is a record of the zone the dns package keeps: made
		// there, it is put in the zone by the package's route
		recs, err := a.Reg.MustClass("DdDnsRecord").List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("type", "TXT")}, Limit: 1000})
		if err != nil {
			return fail("The zone's records could not be read", err)
		}
		placed := false
		for _, r := range recs {
			if strings.Trim(r.String("content"), `"`) == st.Proof && !r.Bool("remove") {
				placed = true
			}
		}
		if !placed {
			h := a.Reg.MustClass("DdDnsRecord")
			if err := h.Save(ctx, h.New(map[string]any{"type": "TXT", "name": "@", "content": st.Proof})); err != nil {
				return fail("The proof could not be put in the zone", err)
			}
			a.log.Info("Google: put the site's proof in its zone", "zone", identifier, "by", by)
		}
	} else if s["site_verification"] != st.Proof {
		if err := a.setGoogle(ctx, by, map[string]string{"site_verification": st.Proof}); err != nil {
			return fail("The proof could not be kept", err)
		}
	}
	reply, err = a.askGoogle(ctx, map[string]any{"action": "verify", "method": method, "identifier": identifier})
	if err != nil {
		return fail("Google could not be asked to verify the site", err)
	}
	if reason, declined := flow.IsDeclined(reply); declined {
		st.State, st.Detail = "waiting", reason
		return a.googleSearchSet(ctx, by, st)
	}
	if _, err := a.askGoogle(ctx, map[string]any{"action": "add_site", "search_property": property}); err != nil {
		return fail("The site is verified, but could not be added to Search Console", err)
	}
	if s["search_property"] != property {
		if err := a.setGoogle(ctx, by, map[string]string{"search_property": property}); err != nil {
			return fail("The Search Console property could not be kept", err)
		}
	}
	a.log.Info("Google: the site is verified and in Search Console", "property", property, "method", method)
	return a.googleSearchSet(ctx, by, googleSearch{})
}

// googleKeepVerifying asks Google again while the proof spreads: every ten
// minutes for an hour, on the node that placed it. One at a time.
func (a *App) googleKeepVerifying(by int64) {
	a.google.mu.Lock()
	if a.google.trying {
		a.google.mu.Unlock()
		return
	}
	a.google.trying = true
	a.google.mu.Unlock()
	defer func() {
		a.google.mu.Lock()
		a.google.trying = false
		a.google.mu.Unlock()
	}()
	for i := 0; i < googleVerifyTries; i++ {
		select {
		case <-a.bg.Done():
			return
		case <-time.After(googleVerifyEvery):
		}
		if a.googleSettings()["refresh_token"] == "" {
			return
		}
		ctx, cancel := context.WithTimeout(a.bg, 2*time.Minute)
		st := a.googleVerify(ctx, by)
		cancel()
		if st.State != "waiting" {
			return
		}
	}
	a.google.mu.Lock()
	st := a.google.search
	a.google.mu.Unlock()
	if st.State == "waiting" {
		st.Detail = "Google still does not see the proof after an hour. Check again from this page once DNS has spread. (" + st.Detail + ")"
		ctx, cancel := context.WithTimeout(a.bg, time.Minute)
		a.googleSearchSet(ctx, by, st)
		cancel()
	}
}

// startGoogle verifies the site again by itself when its address is no
// longer the one Search Console has (a domain became the site's): a while
// after the node starts, once the zones' tokens have been checked.
func (a *App) startGoogle(ctx context.Context, after time.Duration) {
	if a.googleName == "" || a.cfg.Staging != "" {
		return
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(after):
	}
	if ctx.Err() != nil {
		return
	}
	s := a.googleSettings()
	if s["refresh_token"] == "" {
		return
	}
	if _, _, want := a.googleSearchWant(s); want == "" || want == s["search_property"] {
		return
	}
	a.googleSetUp(0)
}

// ---- The figures ----

// googleFigures answers the page's figures: what the listener says of the
// Analytics and the Search Console property, each kept an hour on this node.
func (a *App) googleFigures(rq *request) error {
	if err := a.asksAllowed(rq, a.googlePath); err != nil {
		return err
	}
	if rq.r.Method != http.MethodGet {
		return errStatus(http.StatusMethodNotAllowed, "Method not allowed")
	}
	days := rq.r.URL.Query().Get("days")
	switch days {
	case "7", "28", "90":
	case "":
		days = "28"
	default:
		return errStatus(http.StatusBadRequest, "days is 7, 28 or 90")
	}
	s := a.googleSettings()
	if s["refresh_token"] == "" {
		return writeJSON(rq, http.StatusOK, map[string]any{"error": "No Google account is connected."})
	}
	key := s["property"] + "|" + s["search_property"] + "|" + days
	a.google.mu.Lock()
	kept, ok := a.google.figures[key]
	a.google.mu.Unlock()
	if ok && time.Since(kept.at) < googleFiguresFor {
		return writeJSON(rq, http.StatusOK, kept.out)
	}
	ctx, cancel := context.WithTimeout(rq.ctx(), 40*time.Second)
	defer cancel()
	now := time.Now()
	out := map[string]any{"at": now.UTC().Format(time.RFC3339)}
	whole := true
	for _, part := range []struct{ setting, action, as string }{{"property", "report", "analytics"}, {"search_property", "search_report", "search"}} {
		if s[part.setting] == "" {
			continue
		}
		reply, err := a.askGoogle(ctx, map[string]any{"action": part.action, "days": days})
		if err != nil {
			out[part.as+"_error"], whole = a.googleWhy(err), false
			continue
		}
		out[part.as] = reply["report"]
	}
	if whole { // an answer that failed is asked for again
		a.google.mu.Lock()
		if len(a.google.figures) > 32 {
			a.google.figures = map[string]googleKept{}
		}
		a.google.figures[key] = googleKept{at: now, out: out}
		a.google.mu.Unlock()
	}
	return writeJSON(rq, http.StatusOK, out)
}

// asksAllowed is whether the viewer may have what a section's page asks for:
// the section's own authority, asked again for each answer.
func (a *App) asksAllowed(rq *request, section string) error {
	if rq.p == nil {
		return errStatus(http.StatusUnauthorized, "Please sign in first")
	}
	if section == "" || !rq.p.AdminAllowed(a.sectionLevel(section)) {
		return errForbidden
	}
	return nil
}
