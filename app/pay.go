package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/timeofmind/data-driven-framework-go/generator"
	"github.com/timeofmind/data-driven-framework-go/listener"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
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
// Nothing here takes a payment. A processor is a listener of the routing
// (type paypal, stripe, mollie … — the listeners repository's payment
// package), a payment is a record that flows to it by the class's route, and
// what the processor says is kept on the record by the framework. The server
// only reads the routing to say which ways to pay there are, pushes what
// comes in from outside (a webhook) onto the routing layer, and asks a
// processor a question of its own (do the keys work; send your webhooks
// here) through Registry.Ask.

const payPath = "/_dd/pay"

// isPaymentType reports whether a listener type is a payment processor's.
func isPaymentType(typ string) bool {
	for _, t := range payment.Types() {
		if t == typ {
			return true
		}
	}
	return false
}

// payListenerNames are the processors payments may be made through: the
// ones the owner ticked on Payment Checkout, in their order, and any the
// routing file names itself (paychoice.go).
func (a *App) payListenerNames() []string { return a.payInUse() }

// payAllNames are every processor's listener in the routing, in use or not,
// sorted by name.
func (a *App) payAllNames() []string {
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
	managed := managedBy(rt)
	routed := map[string]bool{}
	var named []string // the processors the routing file names itself, in the route's order
	for _, d := range r.FlowsTo {
		if d.Listener == "" || routed[d.Listener] || !isPaymentType(rt.Listeners[d.Listener].Type) {
			continue
		}
		routed[d.Listener] = true
		if managed[d.Listener] == "" {
			named = append(named, d.Listener)
		}
	}
	// The ones the owner ticked, in the owner's order, then those.
	var out []string
	for _, name := range a.payInUse() {
		if routed[name] && managed[name] != "" {
			out = append(out, name)
		}
	}
	return append(out, named...)
}

// payMode is a payment listener's mode as it is opened: test (its setting,
// or a staging copy, which charges nothing) or live.
func (a *App) payMode(name string) string {
	if listener.Staging() || strings.TrimSpace(a.Reg.Settings(name)["mode"]) == "test" {
		return "test"
	}
	return "live"
}

// payOffer is what a form creating a record of class offers the payer: each
// processor the class flows to that is open, named as the routing names its
// listener (the value the payment's provider slot takes, which the route's
// when reads), then the offline ways to pay the store turned on. nil for a
// class that flows to no payment listener.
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
			continue // waiting for its keys: not a way to pay yet
		}
		m := payment.MethodFor(name, a.Reg.Routing.Listeners[name].Type)
		if a.payMode(name) == "test" {
			m.Flow = "test"
		} else {
			live = true
		}
		if a.payStandIn(name) {
			// A store in test mode that has chosen no processor: a test
			// payment, in no processor's name.
			t := payment.TestMethod()
			m.Kind, m.Label, m.Note = t.Kind, t.Label, t.Note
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
			if m.Kind != "test" {
				pm.Note = note + " Test mode: nothing will be charged."
			}
		}
		if v := words["button"]; v != "" {
			pm.Submit = v
		}
		o.Methods = append(o.Methods, pm)
	}
	o.Test = len(o.Methods) > 0 && !live
	if o.Default == "" {
		// The owner's choice on the payment listener's card.
		for _, marker := range paymentMarkers(a.Reg.Routing) {
			if d := strings.TrimSpace(a.Reg.Settings(marker)["default"]); d != "" {
				o.Default = d
				break
			}
		}
	}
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
	if o.Default == "" {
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
// /_dd/pay/hook/<listener> (payHookURL).
const payHookPath = payPath + "/hook/"

// payHookURL is where a payment listener's processor is to send its events
// ("" when the app has no https address a processor could call).
func (a *App) payHookURL(name string) string {
	base := strings.TrimRight(a.cfg.BaseURL, "/")
	if !strings.HasPrefix(base, "https://") {
		return ""
	}
	return base + a.url(payHookPath) + url.PathEscape(name)
}

// payHook takes a processor's webhook and pushes it onto the routing layer
// under the name <listener>-hook, as it came: its raw body and its form
// values. Who takes it is the routing's (emits) — by convention the
// processor's own listener, which says which payments the webhook names, and
// the payments so named. Nothing of it is believed or acted on here.
//
// Nothing is signed in and no CSRF token is asked for; the answer is 200 for
// anything addressed to a payment listener of the routing — whatever became
// of it, so the processor doesn't retry — and 404 otherwise. The older
// address /_dd/pay/hook/<listener>/<provider>, from when one listener held
// several processors, is taken as the processor's: a webhook set up then
// still arrives.
func (a *App) payHook(w http.ResponseWriter, r *http.Request, rest string) {
	name := ""
	if r.Method == http.MethodPost && a.Reg.Routing != nil {
		if parts := strings.Split(strings.Trim(rest, "/"), "/"); len(parts) <= 2 {
			for _, p := range parts {
				if isPaymentType(a.Reg.Routing.Listeners[p].Type) {
					name = p
					break
				}
			}
		}
	}
	if name == "" {
		http.NotFound(w, r)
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
	pushed := name + "-hook"
	if _, registered := a.Reg.Routing.Emits[pushed]; !registered {
		a.log.Warn("payment webhook: the routing names no one to take it (emits: "+pushed+"); dropped", "listener", name)
	} else if err := a.Reg.Push(r.Context(), pushed, map[string]any{"body": body, "form": form}); err != nil {
		a.log.Warn("payment webhook", "listener", name, "error", err)
	} else {
		a.log.Info("payment webhook", "listener", name)
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write([]byte("ok\n"))
}

// payHookState is what each payment listener's processor said of its
// webhook to the app, as last asked: "" when it is in place, else why not.
type payHookState struct {
	mu   sync.Mutex
	said map[string]string
	kick chan struct{}
}

// payHookSaid is what is known of a listener's webhook; ok is false when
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
	if len(a.payAllNames()) == 0 {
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

// ensurePayHooks asks each live processor to send its payment events to the
// app (the endpoint's action ensure_webhook), and keeps what it said. It
// reports whether every one could be asked (false: not the leader yet, or a
// processor was away).
func (a *App) ensurePayHooks(ctx context.Context) bool {
	done := true
	said := map[string]string{}
	for _, name := range a.payListenerNames() {
		if !a.outletOpen(name) {
			continue
		}
		hookURL := a.payHookURL(name)
		switch {
		case a.payMode(name) == "test":
			said[name] = "test mode: nothing is charged, so nothing waits on the processor"
			continue
		case hookURL == "":
			said[name] = "the app has no https address for the processor to call"
			continue
		case len(a.Reg.Routing.Emits[name+"-hook"]) == 0:
			said[name] = "the app's routing names no one to take it (emits: " + name + "-hook)"
			continue
		case !a.Reg.Leading():
			done = false
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		reply, err := a.Reg.Ask(cctx, name, map[string]any{"action": "ensure_webhook", "webhook_url": hookURL})
		cancel()
		switch {
		case err != nil:
			said[name] = "the processor refused the webhook: " + a.redactFor(name, err.Error())
			a.log.Warn("a processor's webhook could not be set up", "listener", name, "error", said[name])
			if !listener.IsPermanent(err) {
				done = false
			}
		case replyText(reply["webhook"]) == "ok":
			said[name] = ""
		default:
			said[name] = "this processor sends no webhooks"
		}
	}
	a.payHooks.mu.Lock()
	a.payHooks.said = said
	a.payHooks.mu.Unlock()
	return done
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
	rec, err := h.Load(rq.ctx(), id)
	if err != nil {
		return errNotFound
	}
	if ok, _ := a.Reg.Readable(rq.ctx(), rec, rq.p); !ok {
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
	if owner := ownerOf(rec.Class); owner != "" && rec.Int(owner) != rq.p.ID && !rq.p.Admin {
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
	if _, has := out["currency"]; !has {
		if markers := paymentMarkers(a.Reg.Routing); len(markers) > 0 {
			out["currency"] = a.payCurrency(markers[0])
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
