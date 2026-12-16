package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/timeofmind/data-driven-framework-caddy2/app/recordsapi"
	"github.com/timeofmind/data-driven-framework-go/generator"
	"github.com/timeofmind/data-driven-framework-go/layer/flow"
	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
	"github.com/timeofmind/data-driven-framework-listeners/endpoint"
	"github.com/timeofmind/data-driven-framework-listeners/payment"
)

// The payment step's server side (the framework's docs/commerce.md, "The
// payment step"): what a form creating a payment offers (the ways to pay
// the app's routing names, in the store's words), the payment page
// (/_dd/pay/<resource>/<id>) that takes the payer on to the processor, and
// the way back (/_dd/pay/<resource>/<id>/return and /cancel), where the
// payment is marked approved with the processor's token — a save like any
// other, which the routing sends to the processor to capture.
//
// Nothing here takes a payment, and nothing here knows how a processor is
// spoken to. The routing names one payment listener (type payment — the
// listeners repository's payment package), which holds the processors its
// owner turned on as providers. A payment is a record that flows to it by
// the class's route, naming the provider it is for, and what comes back is
// kept on the record by the framework. The server only reads the listener's
// settings to say which ways to pay there are, pushes what comes in from
// outside (a webhook) onto the routing layer, and asks the listener a
// question of its own (do these keys work; send your webhooks here) through
// Registry.Ask.

const payPath = "/_dd/pay"

// isPaymentType reports whether a listener type is the payment listener's.
func isPaymentType(typ string) bool { return typ == payment.GatewayType }

// payProvider is a processor a payment listener's owner turned on: the name
// a payment's provider holds, and the processor it is (the same, unless the
// settings give <name>_type).
type payProvider struct{ Name, Kind string }

// payProviders are the processors in use at a payment listener, in the order
// its settings give them.
func (a *App) payProviders(name string) []payProvider {
	settings := a.Reg.Settings(name)
	var out []payProvider
	for _, p := range flow.ProviderNames(settings["providers"]) {
		kind := strings.TrimSpace(settings[p+"_type"])
		if kind == "" {
			kind = p
		}
		out = append(out, payProvider{Name: p, Kind: kind})
	}
	return out
}

// payListenerNames are the routing's payment listeners, sorted by name.
func (a *App) payListenerNames() []string {
	if a.Reg.Routing == nil {
		return nil
	}
	var out []string
	for name, cfg := range a.Reg.Routing.Listeners {
		if isPaymentType(cfg.Type) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// payListenersFor are the payment listeners a class's records flow to, in
// the order its route names them: the ways to pay a payment of that class,
// in the order a payer is offered them.
func (a *App) payListenersFor(class string) []string {
	rt := a.Reg.Routing
	if rt == nil {
		return nil
	}
	r, ok := rt.Routes[class]
	if !ok {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	for _, d := range r.FlowsTo {
		if d.Listener == "" || seen[d.Listener] || !isPaymentType(rt.Listeners[d.Listener].Type) {
			continue
		}
		seen[d.Listener] = true
		out = append(out, d.Listener)
	}
	return out
}

// payMode is a payment listener's mode as it is opened: test (until its
// owner says live, and always on a staging copy) or live.
func (a *App) payMode(name string) string {
	if listener.Staging() || strings.TrimSpace(a.Reg.Settings(name)["mode"]) != "live" {
		return "test"
	}
	return "live"
}

// payOffer is what a form creating a record of class offers the payer: each
// processor turned on at the payment listener the class flows to, by the
// name the payment's provider slot takes, then the offline ways to pay the
// store turned on. In test mode with no processor turned on there is one
// stand-in way to pay, which charges nothing. nil for a class that flows to
// no payment listener.
func (a *App) payOffer(class string) *ux.PayOffer {
	names := a.payListenersFor(class)
	if len(names) == 0 {
		return nil
	}
	words := a.checkoutValues()
	o := &ux.PayOffer{Field: "provider", Default: words["default"]}
	live := false
	for _, name := range names {
		if !a.outletOpen(name) {
			continue // not open with its settings: not a way to pay yet
		}
		test := a.payMode(name) == "test"
		live = live || !test
		provs := a.payProviders(name)
		if o.Default == "" {
			o.Default = strings.TrimSpace(a.Reg.Settings(name)["default"])
		}
		if len(provs) == 0 && test {
			o.Methods = append(o.Methods, ux.PayMethod{Value: "test", Kind: "test", Label: "Test payment", Note: "Test mode: nothing will be charged.", Flow: "test", Submit: "Pay (test — nothing charged)"})
			continue
		}
		for _, pv := range provs {
			m := payment.MethodFor(pv.Name, pv.Kind)
			if test {
				m.Flow = "test"
			}
			label, note := m.Label, m.Note
			if v := words["label_"+m.Name]; v != "" {
				label = v
			}
			if v := words["note_"+m.Name]; v != "" {
				note = v
			}
			pm := ux.PayMethod{Value: m.Name, Kind: m.Kind, Label: label, Note: note, Flow: m.Flow}
			switch m.Flow {
			case "redirect", "button":
				pm.Submit = "Continue to " + label
			case "test":
				pm.Submit = "Pay (test — nothing charged)"
				pm.Note = note + " Test mode: nothing will be charged."
			}
			if v := words["button"]; v != "" {
				pm.Submit = v
			}
			o.Methods = append(o.Methods, pm)
		}
	}
	o.Test = len(o.Methods) > 0 && !live
	// The offline ways to pay the store turned on (an e-Transfer, in person …).
	// A payment made with one reaches no listener: the shop model has it
	// wait for an admin, who records the money received.
	for _, m := range payment.OfflineMethods() {
		if words[m.Name] != "1" {
			continue
		}
		label, note := m.Label, m.Note
		if v := words["label_"+m.Name]; v != "" {
			label = v
		}
		if v := words["note_"+m.Name]; v != "" {
			note = v
		}
		o.Methods = append(o.Methods, ux.PayMethod{Value: m.Name, Kind: m.Kind, Label: label, Note: note, Flow: m.Flow, Submit: offlineSubmit[m.Name]})
	}
	if len(o.Methods) == 0 {
		return nil
	}
	if len(o.Methods) > 1 && o.Methods[0].Kind == "test" {
		o.Methods = o.Methods[1:] // offline methods offered: no stand-in beside them
	}
	ok := false
	for _, m := range o.Methods {
		ok = ok || m.Value == o.Default
	}
	if !ok {
		o.Default = o.Methods[0].Value
	}
	return o
}

// paymentClassByResource is the class of a payment page's resource: one the
// routing sends to a payment listener.
func (a *App) paymentClassByResource(res string) *model.Class {
	for _, c := range a.Model.Classes() {
		if generator.ResourcePath(c) == res {
			if len(a.payListenersFor(c.Name)) > 0 {
				return c
			}
		}
	}
	return nil
}

// payHookPath is where processors' webhooks reach the app:
// /_dd/pay/hook/<listener>/<provider>.
const payHookPath = payPath + "/hook/"

// payHookURL is the address given to a payment listener for its processors'
// events ("" when the app has no https address a processor could call). The
// listener puts the provider's name after it for each processor.
func (a *App) payHookURL(name string) string {
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if !strings.HasPrefix(base, "https://") {
		return ""
	}
	return base + a.url(payHookPath) + url.PathEscape(name)
}

// payHook takes a processor's webhook, at /_dd/pay/hook/<listener>/<provider>,
// and pushes it onto the routing layer (runtime.WebhookRoute), as it came:
// the provider it is addressed to, its raw body and its form values. The
// framework registered who takes it, from what the payment listener's type
// says of its webhooks: the listener, which says which payments the webhook
// names, and each of those is asked about at once. An app's routing says
// nothing of it. Nothing of a webhook is believed or acted on here.
//
// Nothing is signed in and no CSRF token is asked for. The answer is 404
// for anything not addressed to a provider in use at a payment listener of
// the routing; 429 for a caller, or an address, called more than a processor
// calls; 400 for a call the listener dropped as not the processor's (it did
// not sign it, or it names more payments than an event does); and 200
// otherwise, whatever became of it, so the processor doesn't retry.
func (a *App) payHook(w http.ResponseWriter, r *http.Request, rest string) {
	name, provider := "", ""
	if parts := strings.Split(strings.Trim(rest, "/"), "/"); r.Method == http.MethodPost && a.Reg.Routing != nil && len(parts) == 2 &&
		isPaymentType(a.Reg.Routing.Listeners[parts[0]].Type) {
		for _, pv := range a.payProviders(parts[0]) {
			if pv.Name == parts[1] {
				name, provider = parts[0], pv.Name
			}
		}
	}
	if name == "" {
		http.NotFound(w, r)
		return
	}
	// The address is public and anyone may post to it. A caller that posts
	// more than a processor does is answered 429 and nothing is read; so is
	// the address as a whole, when it is called more than every processor
	// together would.
	ip := a.clientIP(r)
	if !a.limiter.allow("payhook|"+ip, payHookPerCaller, time.Minute) || !a.limiter.allow("payhook*|"+name, payHookInAll, time.Minute) {
		a.log.Warn("a call to the payment webhook address was dropped: too many", "listener", name, "provider", provider, "from", ip)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "too many", http.StatusTooManyRequests)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		http.Error(w, "unreadable", http.StatusBadRequest)
		return
	}
	var form url.Values
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		form, _ = url.ParseQuery(string(body))
	}
	// What a processor signs its calls with: the headers its signature is in
	// and the address the call was sent to, as the processor was given it.
	headers := map[string]any{}
	for k, v := range r.Header {
		if lk := strings.ToLower(k); len(v) > 0 && len(v[0]) <= 4096 && (lk == "stripe-signature" || lk == "x-square-hmacsha256-signature" || strings.HasPrefix(lk, "paypal-")) {
			headers[lk] = v[0]
		}
	}
	sentTo := ""
	if u := a.payHookURL(name); u != "" {
		sentTo = u + "/" + url.PathEscape(provider)
	}
	err = a.Reg.Push(r.Context(), runtime.WebhookRoute(name), map[string]any{"provider": provider, "body": body, "form": form, "headers": headers, "url": sentTo})
	var f *endpoint.Failure
	switch {
	case err == nil:
		a.log.Info("payment webhook", "listener", name, "provider", provider)
	case errors.As(err, &f) && !f.Retry:
		// Not the processor's — unsigned, or naming more payments than an
		// event does: nothing was looked up for it. Said so, for whoever
		// watches for probing, and answered so, for a processor whose
		// signing secret was entered wrong to show the owner.
		a.log.Warn("a call to the payment webhook address was dropped", "listener", name, "provider", provider, "from", ip, "why", f.Message)
		http.Error(w, "not accepted", http.StatusBadRequest)
		return
	default:
		a.log.Warn("payment webhook", "listener", name, "provider", provider, "error", err)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("ok\n"))
}

// How many calls a minute the webhook address takes from one caller, and
// from everyone, before it answers 429. A processor sends an event or two
// for a payment.
var (
	payHookPerCaller = 120
	payHookInAll     = 1200
)

// payHookState is what each processor in use said of its webhook to the app,
// as last asked, by provider name: "" when it is in place, else why not.
type payHookState struct {
	mu   sync.Mutex
	said map[string]string
	kick chan struct{}
}

// payHookSaid is what is known of a provider's webhook; ok is false when
// its processor has not been asked yet.
func (a *App) payHookSaid(name string) (string, bool) {
	a.payHooks.mu.Lock()
	defer a.payHooks.mu.Unlock()
	v, ok := a.payHooks.said[name]
	return v, ok
}

// startPayHooks asks each processor for its webhook: at once, when a payment
// listener is opened again with new settings (kickPayHooks), and again soon
// while a processor could not be asked. On the leader alone — one node sets
// a webhook up.
func (a *App) startPayHooks(ctx context.Context) {
	if len(a.payListenerNames()) == 0 {
		return
	}
	kick := make(chan struct{}, 1)
	a.payHooks.mu.Lock()
	a.payHooks.kick = kick
	a.payHooks.mu.Unlock()
	go func() {
		for {
			wait := 24 * time.Hour
			if !a.ensurePayHooks(ctx) {
				wait = payHookRetry // no leader yet after a start, or a processor was away: soon again
			}
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			case <-kick:
				t.Stop()
			}
		}
	}()
}

// payHookRetry is how soon the processors are asked again when one could not be.
var payHookRetry = time.Minute

func (a *App) kickPayHooks() {
	a.payHooks.mu.Lock()
	kick := a.payHooks.kick
	a.payHooks.mu.Unlock()
	select {
	case kick <- struct{}{}: // nil (no payment listener, a staging copy): never ready
	default:
	}
}

// ensurePayHooks has the payment listener ask each processor in use to send
// its payment events to the app (action ensure_webhook), and keeps what was
// said. It reports whether every one could be asked (false: not the leader
// yet, or a processor was away).
func (a *App) ensurePayHooks(ctx context.Context) bool {
	done := true
	said := map[string]string{}
	for _, name := range a.payListenerNames() {
		if !a.outletOpen(name) {
			continue
		}
		hookURL := a.payHookURL(name)
		for _, pv := range a.payProviders(name) {
			switch {
			case a.payMode(name) == "test":
				said[pv.Name] = "test mode: nothing is charged, so nothing waits on the processor"
				continue
			case hookURL == "":
				said[pv.Name] = "the app has no https address for the processor to call"
				continue
			case !a.Reg.Leading():
				done = false
				continue
			}
			cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
			reply, err := a.Reg.Ask(cctx, name, map[string]any{"action": "ensure_webhook", "provider": pv.Name, "webhook_url": hookURL})
			cancel()
			switch {
			case err != nil:
				said[pv.Name] = "the processor refused the webhook: " + a.redactFor(name, err.Error())
				a.log.Warn("a processor's webhook could not be set up", "listener", name, "provider", pv.Name, "error", said[pv.Name])
				if !flow.IsPermanent(err) {
					done = false
				}
			case replyText(reply["webhook"]) == "ok":
				said[pv.Name] = ""
				a.keepGiven(ctx, name, pv.Name, reply["settings"])
			default:
				said[pv.Name] = "this processor sends no webhooks"
			}
		}
	}
	a.payHooks.mu.Lock()
	a.payHooks.said = said
	a.payHooks.mu.Unlock()
	return done
}

// keepGiven stores what a processor gave as its webhook was set up — the
// secret its calls are signed with — among the listener's settings, sealed
// as a key an owner typed is, and opens the listener again with it: an
// owner pastes nothing in. Only that provider's own settings are taken.
func (a *App) keepGiven(ctx context.Context, name, provider string, given any) {
	changed := map[string]*string{}
	keep := func(setting, v string) {
		if !strings.HasPrefix(setting, provider+"_") || v == "" {
			return
		}
		if err := a.storeSetting(ctx, 0, name, setting, v, true); err != nil {
			a.log.Warn("what a processor gave for its webhook could not be kept", "listener", name, "provider", provider, "setting", setting, "error", err)
			return
		}
		changed[setting] = &v
	}
	switch g := given.(type) {
	case map[string]string:
		for k, v := range g {
			keep(k, v)
		}
	case map[string]any:
		for k, v := range g {
			keep(k, replyText(v))
		}
	}
	if len(changed) == 0 {
		return
	}
	values, _ := storedSettings(ctx, a.Reg, a.cfg.TokenKey, a.log)
	if err := a.reopen(ctx, name, withChanges(values[name], changed)); err != nil {
		a.log.Warn("a payment listener does not open with what its processor gave", "listener", name, "provider", provider, "error", err)
		return
	}
	a.log.Info("a processor's webhook signing secret was kept", "listener", name, "provider", provider)
}

// payPage is what the payment page shows.
type payPage struct {
	API, Then, Step, Say, Detail, Back, ApproveURL string
	ShowLinks                                      bool
}

// pay serves /_dd/pay/<resource>/<id>[/return|/cancel].
func (a *App) pay(rq *request, rest string) error {
	parts := strings.Split(strings.Trim(rest, "/"), "/")
	if len(parts) < 2 || len(parts) > 3 {
		return errNotFound
	}
	c := a.paymentClassByResource(parts[0])
	id, err := strconv.ParseInt(parts[1], 10, 64)
	if c == nil || err != nil || id <= 0 {
		return errNotFound
	}
	step := "start"
	if len(parts) == 3 {
		if parts[2] != "return" && parts[2] != "cancel" {
			return errNotFound
		}
		step = parts[2]
	}
	q := rq.r.URL.Query()
	if rq.p == nil {
		// Signed out on the way back (a session that ended at the processor):
		// signing in brings them back here.
		if a.auth == nil {
			return errNotFound
		}
		http.Redirect(rq.w, rq.r, a.url("/login")+"?next="+url.QueryEscape(rq.r.URL.RequestURI()), http.StatusSeeOther)
		return nil
	}
	h, err := a.Reg.Class(c.Name)
	if err != nil {
		return err
	}
	rec, err := h.For(rq.p).Load(rq.ctx(), id) // the viewer's to read, or not found
	if err != nil {
		return errNotFound
	}
	then := a.sameSite(q.Get("then"))
	if then == "" {
		then = a.sameSite(q.Get("to"))
	}
	if then == "" {
		then = a.url("/")
	}
	if step == "return" || step == "cancel" {
		if step == "return" {
			if err := a.approvePayment(rq, rec, q); err != nil {
				a.log.Warn("payment return", "class", c.Name, "id", id, "error", err)
			}
		}
		u := fmt.Sprintf("%s/%s/%d?step=%s&then=%s", a.url(payPath), parts[0], id, step, url.QueryEscape(then))
		http.Redirect(rq.w, rq.r, u, http.StatusSeeOther)
		return nil
	}
	if s := q.Get("step"); s == "return" || s == "cancel" {
		step = s
	}
	pg := &payPage{API: a.url("/api/v1/" + parts[0] + "/" + strconv.FormatInt(id, 10)), Then: then, Step: step, Back: "Back"}
	switch step {
	case "return":
		pg.Say, pg.Detail = "Finishing your payment…", "Please keep this page open for a moment."
	case "cancel":
		pg.Say, pg.Detail, pg.Back, pg.ShowLinks = "Payment cancelled", "You left the payment page before paying. Nothing was charged.", "Back to try again", true
	default:
		pg.Say, pg.Detail = "Starting your payment…", "One moment while we connect to the payment service."
		if u, _ := rec.Get("approve_url").(string); u != "" {
			pg.ApproveURL = u
		}
	}
	a.site.Render(a.webRequest(rq), "pay", "Payment", pg)
	return nil
}

// sameSite is u when it is a path of this app (or a full URL of its own
// address), else "": where the payer is sent on is never another site.
func (a *App) sameSite(u string) string {
	if u == "" {
		return ""
	}
	if base := strings.TrimRight(a.cfg.BaseURL, "/"); base != "" && strings.HasPrefix(u, base+"/") {
		u = strings.TrimPrefix(u, base)
	}
	if !strings.HasPrefix(u, "/") || strings.HasPrefix(u, "//") || strings.ContainsAny(u, "\\\r\n") {
		return ""
	}
	if p := a.cfg.BasePath; p != "" && !strings.HasPrefix(u, p+"/") && u != p {
		u = p + u
	}
	return u
}

// approvalTokenParams are the references processors put on the return URL:
// PayPal's token, Stripe's session, Square's order, Mollie's and Amazon
// Pay's checkout session.
var approvalTokenParams = []string{"amazonCheckoutSessionId", "token", "session_id", "payment_intent", "orderId", "transactionId"}

// approvePayment marks a payment waiting at the processor approved, with
// the processor's reference: that save flows by the class's route to the
// processor, which captures it. A payment past
// that (already approved, captured, failed) is left as it is.
//
// The payment's status is the processor's and the admins' (the payer may
// not write it): the server records the approval for the payer — theirs
// alone (the payment's owner), and never for an offline method, which the
// store records received itself.
func (a *App) approvePayment(rq *request, rec *runtime.Record, q url.Values) error {
	if st, _ := rec.Get("status").(string); st != "approval_pending" {
		return nil
	}
	if prov, _ := rec.Get("provider").(string); payment.IsOffline(prov) {
		return nil
	}
	if owner := recordsapi.OwnerOf(rec.Class); owner != "" && rec.Int(owner) != rq.p.ID && !rq.p.Admin {
		return fmt.Errorf("not the payer's payment")
	}
	rec.Values["status"] = "approved"
	for _, k := range approvalTokenParams {
		if v := q.Get(k); v != "" {
			if rec.Class.Slot("approval_token") != nil {
				rec.Values["approval_token"] = v
			}
			break
		}
	}
	h, err := a.Reg.Class(rec.Class.Name)
	if err != nil {
		return err
	}
	return h.Save(rq.ctx(), rec)
}

// checkoutSettings is the name the Payment Checkout page's own settings are
// kept under (FrameworkServiceSetting.listener): the store's country, the
// countries it sells and ships to, the methods' words. No listener has it.
const checkoutSettings = "_checkout"

// checkoutValues are the Payment Checkout settings as last read.
func (a *App) checkoutValues() map[string]string {
	a.checkoutMu.Lock()
	defer a.checkoutMu.Unlock()
	return a.checkoutVals
}

func (a *App) setCheckoutValues(v map[string]string) {
	out := map[string]string{}
	for k, val := range v {
		out[k] = val
	}
	a.checkoutMu.Lock()
	a.checkoutVals = out
	a.checkoutMu.Unlock()
}

// shopValues are the store's settings pages read as shop.*: whether it
// ships, its currency (the payment listener's), its country.
func (a *App) shopValues() map[string]any {
	cv := a.checkoutValues()
	out := map[string]any{"ships": cv["ships"] == "1"}
	for _, k := range []string{"etransfer_to", "etransfer_note", "in_person_note", "bank_details", "cheque_note"} {
		if v := cv[k]; v != "" {
			out[k] = v
		}
	}
	if c := cv["country"]; c != "" {
		out["country"] = c
	}
	for _, name := range a.payListenerNames() {
		if a.outletOpen(name) {
			out["currency"] = a.payCurrency(name)
			break
		}
	}
	return out
}

// payCurrency is the currency of a payment that gives none, at a payment
// listener: its currency setting (USD when it has none).
func (a *App) payCurrency(name string) string {
	if c := strings.ToUpper(strings.TrimSpace(a.Reg.Settings(name)["currency"])); c != "" {
		return c
	}
	return "USD"
}

// offlineSubmit is the payment step's button for an offline way to pay.
var offlineSubmit = map[string]string{
	"offline_etransfer": "Place order — pay by e-Transfer",
	"offline_in_person": "Place order — pay in person",
	"offline_bank":      "Place order — pay by bank transfer",
	"offline_cheque":    "Place order — pay by cheque",
}
