package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/timeofmind/data-driven-framework-go/listener"
	"github.com/timeofmind/data-driven-framework-go/shop"
	"github.com/timeofmind/data-driven-framework-go/ux"
	"github.com/timeofmind/data-driven-framework-listeners/payment"
)

// Payment Checkout (the framework's docs/commerce.md, "Payment Checkout"):
// the admin page of an app that takes payments, in the order an owner sets
// it up — the payment processors (each a listener of the routing, its card
// moved here from Service Configuration and checked with its processor), the
// store (its country, its currency — the payment listeners' own setting —
// and the countries it sells to, checked against the processors), shipping
// (none by default; the countries shipped to and the shipping service), and
// what the payer sees. The store's settings are kept as the services' are,
// under _checkout (pay.go); the currency and store name are each payment
// listener's.
//
// Which processors there are is the routing's: one listener per processor.
// What a processor takes and where is the payment package's directory; what
// its account is, and whether its keys work, is asked of it (Registry.Ask,
// action verify).

const (
	checkoutPath      = "/admin/checkout"
	checkoutPathTaken = "/admin/_checkout" // when the app has its own page at checkoutPath
)

// commerceListeners are the configurable listeners the page holds rather
// than Service Configuration: the payment and shipping listeners.
func (a *App) commerceListeners() (pay, ship []string) {
	for _, n := range a.configurable() {
		switch typ := a.Reg.Routing.Listeners[n].Type; {
		case isPaymentType(typ) || typ == listener.PaymentType:
			pay = append(pay, n)
		case typ == "shipping":
			ship = append(ship, n)
		}
	}
	return pay, ship
}

// checkoutOffered: the app takes payments, so the section is in the admin.
func (a *App) checkoutOffered() bool {
	pay, _ := a.commerceListeners()
	return len(pay) > 0
}

// storeOwned are the payment listeners' settings the Store part holds: not
// shown on a processor's card, and not forgotten when that card is saved.
var storeOwned = map[string]bool{"currency": true, "brand_name": true}

type providerCheck struct {
	OK   bool
	Text string
}

type countryOption struct {
	Code, Name string
	Selected   bool
}

type currencyOption struct {
	Code, Name, Refused string
	Selected            bool
}

type storeView struct {
	Name, Currency, Country, SellsTo string
	NameFixed, CurrencyFixed         bool
	Countries, SellCountries         []countryOption
	Currencies                       []currencyOption
}

type shippingView struct {
	Ships     bool
	ShipTo    string
	Countries []countryOption
	Services  []serviceView
}

type methodView struct {
	Name, Kind, DefaultLabel, DefaultNote, Label, Note string
	Default                                            bool
}

// offlineView is one offline way to pay on the page: on or off, and the
// store's instructions for it.
type offlineView struct {
	Name, Label, Note string
	On                bool
	Fields            []offlineField
}

type offlineField struct {
	Name, Label, Value, Placeholder, Help string
	Multiline                             bool
}

// offlineFields are each offline method's instructions (kept under
// _checkout, read by pages as shop.<name>).
var offlineFields = map[string][]offlineField{
	"offline_etransfer": {{Name: "etransfer_to", Label: "Send e-Transfers to", Placeholder: "payments@yourclub.org", Help: "The email (or phone) your bank account takes Interac e-Transfers at — set up autodeposit so no security question is needed."},
		{Name: "etransfer_note", Label: "Anything else to say", Placeholder: "e.g. The security answer is chess2026", Multiline: true}},
	"offline_in_person": {{Name: "in_person_note", Label: "How and where", Placeholder: "e.g. Cash or cheque at the check-in table before round 1.", Multiline: true}},
	"offline_bank":      {{Name: "bank_details", Label: "Bank details", Placeholder: "Account name, institution, transit and account numbers", Multiline: true}},
	"offline_cheque":    {{Name: "cheque_note", Label: "Payable to, and where to send it", Placeholder: "e.g. Payable to Victoria Junior Chess Society, mailed to …", Multiline: true}},
}

type checkoutPage struct {
	Message, Error string
	NoKey, Live    bool
	Action         string
	Problems       []string
	Processors     []serviceView
	Checks         map[string]providerCheck
	Store          storeView
	Shipping       shippingView
	Methods        []methodView
	Button         string
	Offline        []offlineView
}

// checkout serves the page and its saves.
func (a *App) checkout(rq *request) error {
	if ok, err := a.adminSection(rq, a.checkoutPath); !ok {
		return err
	}
	if !a.checkoutOffered() {
		return errNotFound
	}
	pg := &checkoutPage{NoKey: len(a.cfg.TokenKey) == 0, Action: a.url(a.checkoutPath)}
	if rq.r.Method == http.MethodPost {
		anchor, msg, err := a.saveCheckout(rq)
		var he *httpError
		switch {
		case errors.As(err, &he):
			return err
		case err != nil:
			pg.Error = err.Error()
		default:
			// What was saved on the payment listener's card decides which
			// processors are open, and with what: they are opened again.
			a.syncSettings(rq.ctx())
			http.Redirect(rq.w, rq.r, a.url(a.checkoutPath)+"?done="+url.QueryEscape(msg)+"#"+anchor, http.StatusSeeOther)
			return nil
		}
	} else {
		a.syncSettings(rq.ctx())
		pg.Message = rq.r.URL.Query().Get("done")
	}
	a.fillCheckout(rq.ctx(), pg)
	a.site.Render(a.webRequest(rq), "checkout", "Payment Checkout", pg)
	return nil
}

// fillCheckout builds the page from the routing, what is stored, and the
// processors' answers.
func (a *App) fillCheckout(ctx context.Context, pg *checkoutPage) {
	payNames, shipNames := a.commerceListeners()
	views := map[string]serviceView{}
	for _, sv := range a.serviceViews(ctx) {
		views[sv.Name] = sv
	}
	cv := a.checkoutValues()
	pg.Checks = map[string]providerCheck{}
	// The processors that are open take payments; one still waiting for its
	// keys is on the page to be given them, and is checked against nothing.
	var kinds []providerKind
	for _, n := range payNames {
		sv := views[n]
		sv.Fields, sv.Advanced = withoutStoreOwned(sv.Fields), withoutStoreOwned(sv.Advanced)
		typ := a.Reg.Routing.Listeners[n].Type
		if typ == listener.PaymentType {
			// The payment listener's card: every processor on offer, each
			// with its tick box and its own settings; the ones ticked are
			// checked with their processor.
			for i := range sv.Providers {
				kind := sv.Providers[i].Type
				if c := payment.Countries(kind); len(c) > 0 {
					sv.Providers[i].Countries = "Accounts in: " + strings.Join(c, ", ")
					if note := payment.CountriesNote(kind); note != "" {
						sv.Providers[i].Countries += " — " + note
					}
				} else if note := payment.CountriesNote(kind); note != "" {
					sv.Providers[i].Countries = note
				}
				if cs := payment.Currencies(kind); len(cs) > 0 {
					sv.Providers[i].Currencies = strings.Join(cs, ", ")
				} else if note := payment.CurrenciesNote(kind); note != "" {
					sv.Providers[i].Currencies = note
				}
			}
			pg.Processors = append(pg.Processors, sv)
			for _, p := range inUseOf(n, a.Reg.Settings(n), managedBy(a.Reg.Routing)) {
				if a.payStandIn(p) {
					continue // nothing ticked yet: the test mode's stand-in
				}
				if !a.outletOpen(p) {
					why := "its settings are not all given"
					if err := a.Reg.Unconfigured(p); err != nil {
						why = a.redactFor(p, err.Error())
					}
					pg.Checks[p] = providerCheck{Text: "Not set up yet: " + why}
					continue
				}
				pg.Live = pg.Live || a.payMode(p) == "live"
				kinds = append(kinds, providerKind{listener: p, name: p, kind: a.Reg.Routing.Listeners[p].Type})
			}
			continue
		}
		if c := payment.Countries(typ); len(c) > 0 {
			sv.Summary += " Accounts in: " + strings.Join(c, ", ") + "."
		}
		if note := payment.CountriesNote(typ); note != "" {
			sv.Summary += " " + note
		}
		pg.Processors = append(pg.Processors, sv)
		if !a.outletOpen(n) {
			continue
		}
		pg.Live = pg.Live || a.payMode(n) == "live"
		kinds = append(kinds, providerKind{listener: n, name: n, kind: typ})
	}
	accounts := a.verifyProviders(ctx, kinds)
	// The store
	first := ""
	if len(payNames) > 0 {
		first = payNames[0]
	}
	merged := a.Reg.Settings(first)
	routed := a.Reg.Routing.Listeners[first].Settings
	st := storeView{Name: merged["brand_name"], Currency: a.payCurrency(first), Country: cv["country"], SellsTo: cv["sells_to"]}
	_, st.NameFixed = routed["brand_name"]
	_, st.CurrencyFixed = routed["currency"]
	if st.SellsTo == "" {
		st.SellsTo = "all"
	}
	sell := set(shop.ParseCountries(cv["sell_countries"]))
	for _, c := range shop.Countries() {
		st.Countries = append(st.Countries, countryOption{Code: c.Code, Name: c.Name, Selected: c.Code == st.Country})
		st.SellCountries = append(st.SellCountries, countryOption{Code: c.Code, Name: c.Name, Selected: sell[c.Code]})
	}
	listed := false
	for _, c := range shop.Currencies() {
		o := currencyOption{Code: c.Code, Name: c.Name, Selected: c.Code == st.Currency, Refused: refusedBy(kinds, c.Code)}
		listed = listed || o.Selected
		st.Currencies = append(st.Currencies, o)
	}
	if !listed {
		st.Currencies = append([]currencyOption{{Code: st.Currency, Name: shop.CurrencyName(st.Currency), Selected: true, Refused: refusedBy(kinds, st.Currency)}}, st.Currencies...)
	}
	pg.Store = st
	// What the processors and the store's choices say of each other.
	for _, k := range kinds {
		key := k.name
		acc := accounts[k.name]
		var bits []string
		ok := acc.err == nil
		switch {
		case acc.err != nil:
			bits = append(bits, "The keys don't work: "+acc.err.Error())
		case acc.skipped != "":
			bits = append(bits, acc.skipped)
		case acc.account == nil && a.payMode(k.name) == "test":
			// TODO(listeners): in test mode the keys an admin gave used to
			// be checked all the same (a provider opened from them for the
			// asking). An endpoint in test mode calls no processor, and the
			// server opens none itself: its action verify would have to
			// check the keys it holds when it has some.
			bits = append(bits, "Test mode: no processor is called, so its keys are not checked until it is live.")
		case acc.account == nil:
			bits = append(bits, "Can't be checked until a payment is made: its keys are only used at checkout.")
		default:
			s := "✓ Connected"
			if acc.account.Name != "" {
				s += " to " + acc.account.Name
			}
			if acc.account.Test {
				s += " (sandbox)"
			}
			if acc.account.Country != "" {
				s += " · " + shop.CountryName(acc.account.Country)
			}
			if len(acc.account.Currencies) > 0 {
				s += " · " + strings.Join(acc.account.Currencies, ", ")
			}
			bits = append(bits, s)
			if acc.account.Country != "" && st.Country != "" && acc.account.Country != st.Country {
				pg.Problems = append(pg.Problems, fmt.Sprintf("%s's account is in %s, but the store is in %s.", key, shop.CountryName(acc.account.Country), shop.CountryName(st.Country)))
			}
			if k.kind == "square" && len(acc.account.Currencies) > 0 && acc.account.Currencies[0] != st.Currency {
				ok = false
				pg.Problems = append(pg.Problems, fmt.Sprintf("%s's location takes %s only, but the store's currency is %s: payments through it would fail.", key, acc.account.Currencies[0], st.Currency))
			}
		}
		if !payment.TakesCurrency(k.kind, st.Currency) {
			ok = false
			pg.Problems = append(pg.Problems, fmt.Sprintf("%s doesn't take %s: choose another currency, or take it out of the app's routing.", key, st.Currency))
		}
		if st.Country != "" && !payment.InCountry(k.kind, st.Country) {
			pg.Problems = append(pg.Problems, fmt.Sprintf("%s has no accounts in %s.", key, shop.CountryName(st.Country)))
		}
		// Whether the processor tells the app when a payment moves (its
		// webhook, pushed onto the routing layer: pay.go). Without it a
		// waiting payment is settled when its payer comes back, or when the
		// routing has the processor asked about it (a route's every).
		if a.payMode(k.name) == "live" && acc.err == nil {
			switch ws, asked := a.payHookSaid(k.name); {
			case !asked:
				bits = append(bits, "· Webhook: not set up yet.")
			case ws == "":
				bits = append(bits, "· Webhook in place: a payment settles even if the payer never comes back.")
			default:
				bits = append(bits, "· Webhook: "+ws+". A payment waiting on its payer is settled when they come back, or when the app's routing has the processor asked about it.")
			}
		}
		pg.Checks[key] = providerCheck{OK: ok, Text: strings.Join(bits, " ")}
	}
	// TODO(listeners): the framework's service-card template (web-ux
	// templates/services.html) shows a check on a provider's card only
	// (index $checks .Name inside range .Providers), and a processor is now a
	// service of its own with no providers: the card needs to show
	// index $checks .S.Name. Until it does, the check is said with the
	// card's summary, and a failing one among the page's problems.
	for i := range pg.Processors {
		c, has := pg.Checks[pg.Processors[i].Name]
		if !has {
			continue
		}
		pg.Processors[i].Summary = strings.TrimSpace(pg.Processors[i].Summary + " " + c.Text)
		if acc := accounts[pg.Processors[i].Name]; acc.err != nil {
			pg.Problems = append(pg.Problems, pg.Processors[i].Name+": the keys don't work: "+acc.err.Error())
		}
	}
	if st.Country == "" {
		pg.Problems = append(pg.Problems, "Choose the store's country (Store, below), so the processors can be checked against it.")
	}
	if st.SellsTo == "only" && len(sell) == 0 {
		pg.Problems = append(pg.Problems, "The store sells to no country: choose the countries it sells to, or All countries.")
	}
	// Shipping
	sh := shippingView{Ships: cv["ships"] == "1", ShipTo: cv["ship_to"]}
	if sh.ShipTo == "" {
		sh.ShipTo = "sells"
	}
	ship := set(shop.ParseCountries(cv["ship_countries"]))
	for _, c := range shop.Countries() {
		sh.Countries = append(sh.Countries, countryOption{Code: c.Code, Name: c.Name, Selected: ship[c.Code]})
	}
	for _, n := range shipNames {
		sh.Services = append(sh.Services, views[n])
	}
	pg.Shipping = sh
	// At checkout
	for _, k := range kinds {
		m := payment.MethodFor(k.name, k.kind)
		pg.Methods = append(pg.Methods, methodView{Name: k.name, Kind: k.kind, DefaultLabel: m.Label, DefaultNote: m.Note,
			Label: cv["label_"+k.name], Note: cv["note_"+k.name], Default: cv["default"] == k.name})
	}
	pg.Button = cv["button"]
	for _, m := range payment.OfflineMethods() {
		ov := offlineView{Name: m.Name, Label: m.Label, Note: m.Note, On: cv[m.Name] == "1"}
		for _, f := range offlineFields[m.Name] {
			f.Value = cv[f.Name]
			ov.Fields = append(ov.Fields, f)
		}
		pg.Offline = append(pg.Offline, ov)
		if ov.On {
			pg.Methods = append(pg.Methods, methodView{Name: m.Name, Kind: m.Kind, DefaultLabel: m.Label, DefaultNote: m.Note,
				Label: cv["label_"+m.Name], Note: cv["note_"+m.Name], Default: cv["default"] == m.Name})
		}
	}
}

func withoutStoreOwned(fs []ux.FormField) []ux.FormField {
	var out []ux.FormField
	for _, f := range fs {
		if !storeOwned[strings.TrimPrefix(f.Name, "s_")] {
			out = append(out, f)
		}
	}
	return out
}

func set(list []string) map[string]bool {
	m := map[string]bool{}
	for _, v := range list {
		m[v] = true
	}
	return m
}

type providerKind struct{ listener, name, kind string }

// refusedBy names the processors in use that do not take a currency, "" when
// all do.
func refusedBy(kinds []providerKind, currency string) string {
	var out []string
	for _, k := range kinds {
		if !payment.TakesCurrency(k.kind, currency) {
			out = append(out, k.name)
		}
	}
	return strings.Join(out, ", ")
}

// payAccount is what a processor says of the account its keys open.
type payAccount struct {
	Name, Country string
	Currencies    []string
	Test          bool
}

type accountCheck struct {
	account *payAccount
	err     error
	skipped string
}

// verifyProviders asks each processor that is open about its account, at
// once: the question is put to its listener (action verify), which answers
// verified with the account, or unverified when the processor cannot be
// asked (or is not called at all: test mode).
func (a *App) verifyProviders(ctx context.Context, kinds []providerKind) map[string]accountCheck {
	out := map[string]accountCheck{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	for _, k := range kinds {
		wg.Add(1)
		go func(k providerKind) {
			defer wg.Done()
			var c accountCheck
			reply, err := a.Reg.Ask(ctx, k.listener, map[string]any{"action": "verify"})
			switch {
			case err != nil:
				c.err = errors.New(a.redactFor(k.listener, err.Error()))
			case replyText(reply["status"]) == "verified":
				c.account = &payAccount{Name: replyText(reply["name"]), Country: replyText(reply["country"]), Currencies: replyStrings(reply["currencies"])}
				c.account.Test, _ = reply["test"].(bool)
			}
			mu.Lock()
			out[k.name] = c
			mu.Unlock()
		}(k)
	}
	wg.Wait()
	return out
}

// saveCheckout carries out one of the page's forms: the anchor to come back
// to, what to say, or why not.
func (a *App) saveCheckout(rq *request) (anchor, msg string, err error) {
	f := rq.r.PostForm
	ctx := rq.ctx()
	payNames, shipNames := a.commerceListeners()
	switch f.Get("op") {
	case "service":
		name := f.Get("listener")
		var except map[string]bool
		ok := false
		for _, n := range payNames {
			if n == name {
				ok, except = true, storeOwned
			}
		}
		for _, n := range shipNames {
			ok = ok || n == name
		}
		if !ok {
			return "", "", errStatus(http.StatusBadRequest, "That service is not on this page")
		}
		if err := a.saveServiceExcept(rq, name, except); err != nil {
			return "", "", err
		}
		if err := a.Reg.Unconfigured(name); err != nil {
			return "svc-" + name, fmt.Sprintf("Saved %s. It is not ready yet: %v", name, err), nil
		}
		return "svc-" + name, "Saved " + name + ".", nil
	case "store":
		if len(payNames) == 0 {
			return "", "", errNotFound
		}
		country := strings.ToUpper(strings.TrimSpace(f.Get("country")))
		if country != "" && !shop.IsCountry(country) {
			return "", "", errors.New("choose the store's country from the list")
		}
		sellsTo := f.Get("sells_to")
		if sellsTo != "except" && sellsTo != "only" {
			sellsTo = "all"
		}
		sell := shop.ParseCountries(strings.Join(f["sell_country"], ","))
		if sellsTo == "only" && len(sell) == 0 {
			return "", "", errors.New("choose at least one country the store sells to, or All countries")
		}
		for _, n := range payNames {
			routed := a.Reg.Routing.Listeners[n].Settings
			changed := map[string]*string{}
			if _, fixed := routed["currency"]; !fixed {
				cur := strings.ToUpper(strings.TrimSpace(f.Get("currency")))
				if len(cur) != 3 {
					return "", "", errors.New("choose the store's currency")
				}
				for _, p := range a.payInUse() {
					if a.outletOpen(p) && !a.payStandIn(p) && !payment.TakesCurrency(a.Reg.Routing.Listeners[p].Type, cur) {
						return "", "", fmt.Errorf("%s doesn't take %s: untick it under Payment processors, or choose another currency", p, cur)
					}
				}
				if err := a.storeSetting(ctx, rq.p.ID, n, "currency", cur, false); err != nil {
					return "", "", err
				}
				changed["currency"] = &cur
			}
			if _, fixed := routed["brand_name"]; !fixed {
				name := strings.TrimSpace(f.Get("brand_name"))
				if name == "" {
					if err := a.forgetSetting(ctx, n, "brand_name"); err != nil {
						return "", "", err
					}
					changed["brand_name"] = nil
				} else {
					if err := a.storeSetting(ctx, rq.p.ID, n, "brand_name", name, false); err != nil {
						return "", "", err
					}
					changed["brand_name"] = &name
				}
			}
			a.reopenWith(ctx, n, changed, rq.p.ID)
		}
		if err := a.storeCheckout(ctx, rq.p.ID, map[string]string{"country": country, "sells_to": sellsTo, "sell_countries": strings.Join(sell, ",")}); err != nil {
			return "", "", err
		}
		return "store", "Saved the store.", nil
	case "shipping":
		ships := f.Get("no_shipping") != "1"
		shipTo := f.Get("ship_to")
		if shipTo != "only" {
			shipTo = "sells"
		}
		countries := shop.ParseCountries(strings.Join(f["ship_country"], ","))
		if ships && shipTo == "only" && len(countries) == 0 {
			return "", "", errors.New("choose at least one country the store ships to")
		}
		v := map[string]string{"ships": "", "ship_to": shipTo, "ship_countries": strings.Join(countries, ",")}
		if ships {
			v["ships"] = "1"
		}
		if err := a.storeCheckout(ctx, rq.p.ID, v); err != nil {
			return "", "", err
		}
		if ships {
			return "shipping", "Shipping is on.", nil
		}
		return "shipping", "No shipping: checkout asks for no shipping address.", nil
	case "offline":
		v := map[string]string{}
		for _, m := range payment.OfflineMethods() {
			on := f.Get(m.Name) == "1"
			v[m.Name] = ""
			if on {
				v[m.Name] = "1"
			}
			for _, fl := range offlineFields[m.Name] {
				v[fl.Name] = strings.TrimSpace(f.Get(fl.Name))
			}
			if on && m.Name == "offline_etransfer" && v["etransfer_to"] == "" {
				return "", "", errors.New("give the email (or phone) e-Transfers are sent to")
			}
		}
		if err := a.storeCheckout(ctx, rq.p.ID, v); err != nil {
			return "", "", err
		}
		return "offline", "Saved the other ways to pay.", nil
	case "methods":
		v := map[string]string{"default": strings.TrimSpace(f.Get("default")), "button": strings.TrimSpace(f.Get("button"))}
		names := append([]string{}, a.payInUse()...)
		for _, m := range payment.OfflineMethods() {
			names = append(names, m.Name)
		}
		for _, p := range names {
			v["label_"+p] = strings.TrimSpace(f.Get("label_" + p))
			v["note_"+p] = strings.TrimSpace(f.Get("note_" + p))
		}
		if err := a.storeCheckout(ctx, rq.p.ID, v); err != nil {
			return "", "", err
		}
		return "methods", "Saved the checkout's wording.", nil
	}
	return "", "", errStatus(http.StatusBadRequest, "Unknown form")
}

// storeCheckout keeps Payment Checkout settings ("" forgets one) and takes
// them at once on this node (the others read them within settingsEvery).
func (a *App) storeCheckout(ctx context.Context, by int64, v map[string]string) error {
	cur := a.checkoutValues()
	next := map[string]string{}
	for k, val := range cur {
		next[k] = val
	}
	keys := make([]string, 0, len(v))
	for k := range v {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		val := v[k]
		if val == "" {
			if err := a.forgetSetting(ctx, checkoutSettings, k); err != nil {
				return err
			}
			delete(next, k)
			continue
		}
		if err := a.storeSetting(ctx, by, checkoutSettings, k, val, false); err != nil {
			return err
		}
		next[k] = val
	}
	a.setCheckoutValues(next)
	return nil
}

// reopenWith opens a listener again with the stored settings and a save's
// own changes over them.
func (a *App) reopenWith(ctx context.Context, name string, changed map[string]*string, by int64) {
	values, _ := storedSettings(ctx, a.Reg, a.cfg.TokenKey, a.log)
	if err := a.reopen(ctx, name, withChanges(values[name], changed)); err != nil {
		a.log.Warn("a service does not open with its settings", "listener", name, "by", by, "error", err)
	}
}

// redactFor takes a listener's secrets out of a message about it (a
// processor's answer that repeats the key it was given), so no key reaches
// a page or the log.
func (a *App) redactFor(name string, msg string) string {
	own := map[string]string{}
	settings := a.Reg.Settings(name)
	for _, st := range infosByType()[a.Reg.Routing.Listeners[name].Type].Settings {
		if st.Secret {
			own[st.Name] = settings[st.Name]
		}
	}
	return redact(msg, own)
}

// redact takes the settings given out of a message.
func redact(msg string, own map[string]string) string {
	for _, v := range own {
		if len(v) >= 6 {
			msg = strings.ReplaceAll(msg, v, "(the key you gave)")
		}
	}
	return msg
}
