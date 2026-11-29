package app

import (
	"sort"
	"strings"
	"sync"

	"github.com/timeofmind/data-driven-framework-go/listener"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/shop"
	"github.com/timeofmind/data-driven-framework-listeners/payment"
)

// The store's owner chooses the payment processors. An app's routing only
// says that it takes payments (a listener of type payment: the framework's
// listener.PaymentType); it names no processor. Every processor this server
// was built with is offered on the admin area's Payment Checkout page, where
// the owner ticks the ones in use, orders them and gives each its keys —
// kept, as they always were, under the payment listener's name: providers
// (the ones ticked), mode (test until the owner says live), default, and each
// processor's own settings under its name (stripe_secret_key).
//
// Each processor is still an endpoint of its own, and a payment still flows
// to the one its provider names. So the server puts a listener for each
// processor into the routing as it is loaded (expandPayments), under the
// processor's name, and opens the ones the owner ticked with their settings
// read out of the payment listener's (derivePayments). One not ticked is
// given nothing, so it stays closed — and where it opens all the same (a
// staging copy opens every processor in test mode), it is offered to no
// payer: payInUse is asked, never whether it happens to be open.

// payManaged says, for a routing, which of its processor listeners the
// server put there, and for which payment listener.
var payManaged sync.Map // *routing.Routing → map[processor]string

func managedBy(rt *routing.Routing) map[string]string {
	if v, ok := payManaged.Load(rt); ok {
		return v.(map[string]string)
	}
	return nil
}

// paymentMarkers are the routing's payment listeners (type payment), sorted.
func paymentMarkers(rt *routing.Routing) []string {
	var out []string
	for name, cfg := range rt.Listeners {
		if cfg.Type == listener.PaymentType {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// expandPayments gives a routing that says the app takes payments a
// listener for every processor on offer, each under the processor's own
// name, and the entries that send a payment to the one its provider names:
// for a class whose route names the payment listener, in its place; for the
// shop's ShopPayment by shop.Route, after. A processor the routing file
// names itself is left as the file has it.
func expandPayments(rt *routing.Routing, m *model.Model) error {
	markers := paymentMarkers(rt)
	if len(markers) == 0 {
		return nil
	}
	marker := markers[0]
	managed := map[string]string{}
	for _, typ := range payment.Types() {
		if _, named := rt.Listeners[typ]; named {
			continue
		}
		s := map[string]string{}
		for _, k := range []string{"currency", "brand_name"} {
			if v := rt.Listeners[marker].Settings[k]; v != "" {
				s[k] = v
			}
		}
		rt.Listeners[typ] = listener.Config{Name: typ, Type: typ, Settings: s}
		managed[typ] = marker
	}
	payManaged.Store(rt, managed)
	isMarker := map[string]bool{}
	for _, n := range markers {
		isMarker[n] = true
	}
	var classes []string
	for class, r := range rt.Routes {
		var kept []routing.Destination
		named := false
		for _, d := range r.FlowsTo {
			if isMarker[d.Listener] {
				named = true
				continue // the processors' entries take its place
			}
			kept = append(kept, d)
		}
		if named {
			r.FlowsTo = kept
			rt.Routes[class] = r
			classes = append(classes, class)
		}
	}
	sort.Strings(classes)
	for _, class := range classes {
		if err := shop.RouteClass(rt, m, class); err != nil {
			return err
		}
	}
	return nil
}

// oldSandbox are the processors whose environment the old payment listener
// took as sandbox when the owner said nothing: their endpoints now want it
// said, so it is — nobody's sandbox account goes live by an upgrade.
var oldSandbox = map[string]bool{"paypal": true, "square": true, "klarna": true, "amazonpay": true}

// derivePayments reads each processor's settings out of its payment
// listener's, as the owner stored them: for every processor ticked
// (providers), the mode, the store's currency and name, and the
// processor's own (stripe_secret_key → secret_key). A processor not ticked
// is given nothing. With nothing ticked and the store in test mode, the
// first processor stands in, so a new shop takes a test payment end to end
// before its owner has an account anywhere.
func derivePayments(rt *routing.Routing, values map[string]map[string]string, secrets map[string]map[string]bool) {
	managed := managedBy(rt)
	if len(managed) == 0 {
		return
	}
	for _, marker := range paymentMarkers(rt) {
		ms := withStored(rt.Listeners[marker].Settings, values[marker])
		mode := strings.TrimSpace(ms["mode"])
		if mode == "" {
			mode = "test"
		}
		for _, p := range inUseOf(marker, ms, managed) {
			d := map[string]string{"mode": mode}
			sec := map[string]bool{}
			for _, k := range []string{"currency", "brand_name"} {
				if v := ms[k]; v != "" {
					d[k] = v
				}
			}
			for k, v := range ms {
				if own, ok := strings.CutPrefix(k, p+"_"); ok && own != "type" && v != "" {
					d[own] = v
					if secrets[marker][k] {
						sec[own] = true
					}
				}
			}
			if oldSandbox[p] && d["environment"] == "" {
				d["environment"] = "sandbox"
			}
			for k, v := range values[p] { // what is stored for the processor itself wins
				d[k] = v
			}
			for k := range secrets[p] {
				sec[k] = true
			}
			values[p], secrets[p] = d, sec
		}
	}
}

// inUseOf are a payment listener's processors in use, in the owner's order.
func inUseOf(marker string, settings map[string]string, managed map[string]string) []string {
	var out []string
	for _, p := range listener.ProviderNames(settings["providers"]) {
		if managed[p] == marker {
			out = append(out, p)
		}
	}
	if mode := strings.TrimSpace(settings["mode"]); len(out) == 0 && (mode == "" || mode == "test") {
		for _, typ := range payment.Types() { // the stand-in of a store in test mode with no processor yet
			if managed[typ] == marker {
				return []string{typ}
			}
		}
	}
	return out
}

// payInUse are the processors payments may be made through, in the order a
// payer is offered them: the ones the owner ticked, then any the routing
// file names itself.
func (a *App) payInUse() []string {
	rt := a.Reg.Routing
	if rt == nil {
		return nil
	}
	managed := managedBy(rt)
	var out []string
	for _, marker := range paymentMarkers(rt) {
		out = append(out, inUseOf(marker, a.Reg.Settings(marker), managed)...)
	}
	var named []string
	for name, cfg := range rt.Listeners {
		if isPaymentType(cfg.Type) && managed[name] == "" {
			named = append(named, name)
		}
	}
	sort.Strings(named)
	return append(out, named...)
}

// payStandIn reports whether a processor is only standing in for a store in
// test mode that has chosen none: the payer is shown a test payment, not
// that processor's name.
func (a *App) payStandIn(name string) bool {
	rt := a.Reg.Routing
	marker := managedBy(rt)[name]
	if marker == "" {
		return false
	}
	for _, p := range listener.ProviderNames(a.Reg.Settings(marker)["providers"]) {
		if p == name {
			return false
		}
	}
	return true
}
