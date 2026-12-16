package app

import (
	"net/http"
	"sort"
	"strconv"

	"github.com/timeofmind/data-driven-framework-go/layer/flow"
	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-listeners/endpoint"
)

// Services an owner activates (Service Configuration's "Unused services").
//
// Every public kind of service the server was built with that has something
// to be given (a key, an address) can be activated for the app — the same
// kind more than once (a mail service for receipts, another for a
// newsletter). The owner is not asked to name it: a name is an arbitrary
// string to them, so the server gives one — the kind's own (mail), then
// mail_2, mail_3 (activatedName). Activating one keeps its name and kind with the app's other
// stored settings, where every node of the app reads them; it then has its
// card, and is given its keys and whatever else it takes.
//
// Nothing is sent to an activated service, and it is not part of the
// running app: what data goes to it is the app developer's to say — in the
// model and the routing, where the service is named as it was activated.
// From then it is a service of the routing like any other, and the settings
// the owner stored under that name are the ones it opens with.
const activatedSettings = "_services" // setting: the service's name; value: its kind (a listener type)

// activatedName is the name a newly activated service of a kind is given:
// the kind's, or the first of <kind>_2, <kind>_3 … the app has no service by.
func (a *App) activatedName(typ string) string {
	name := typ
	for n := 2; ; n++ {
		if _, _, taken := a.serviceCfg(name); !taken {
			return name
		}
		name = typ + "_" + strconv.Itoa(n)
	}
}

// givenByAnOwner reports whether a kind of service has anything an owner
// gives it before it runs: a setting it does not open without, or providers
// to choose. One with neither (a fetcher of pictures) has nothing to
// activate in advance, and its card nothing to fill in.
func givenByAnOwner(info flow.Info) bool {
	if len(info.Providers) > 0 {
		return true
	}
	for _, s := range info.Settings {
		if s.Required && !s.Operator {
			return true
		}
	}
	return false
}

func (a *App) setActivated(v map[string]string) {
	out := make(map[string]string, len(v))
	for k, val := range v {
		out[k] = val
	}
	a.choicesMu.Lock()
	a.activated = out
	a.choicesMu.Unlock()
}

// activatedServices are the services owners activated that the routing does
// not name (yet): name → kind.
func (a *App) activatedServices() map[string]string {
	a.choicesMu.Lock()
	defer a.choicesMu.Unlock()
	return activatedOf(a.Reg.Routing, a.activated)
}

// activatedOf are the services of the stored activations (name → kind)
// the routing does not name, of a kind the server offers.
func activatedOf(rt *routing.Routing, activated map[string]string) map[string]string {
	infos := infosByType()
	out := map[string]string{}
	for name, typ := range activated {
		if _, routed := rt.Listeners[name]; routed {
			continue // hooked up: the routing's own now
		}
		if info, ok := infos[typ]; ok && !info.Private {
			out[name] = typ
		}
	}
	return out
}

// serviceCfg is a service of the page: one the routing names (routed), or
// one an owner activated, which has no settings but those stored for it.
func (a *App) serviceCfg(name string) (cfg flow.Config, routed, ok bool) {
	if cfg, ok := a.Reg.Routing.Listeners[name]; ok {
		return cfg, true, true
	}
	if typ, ok := a.activatedServices()[name]; ok {
		return flow.Config{Name: name, Type: typ, Settings: map[string]string{}}, false, true
	}
	return flow.Config{}, false, false
}

// serviceSettings are a service's settings as it runs with them — or, for
// one only activated, as they are stored.
func (a *App) serviceSettings(name string, routed bool, stored map[string]string) map[string]string {
	if routed {
		return a.Reg.Settings(name)
	}
	return withStored(nil, stored)
}

// serviceProblem is why a service is not ready: one of the routing, why it
// is not open; one only activated, why it would not open with what is
// stored for it (it is opened to see, and closed again).
func (a *App) serviceProblem(cfg flow.Config, routed bool, stored map[string]string) error {
	if routed {
		return a.Reg.Unconfigured(cfg.Name)
	}
	cfg.Model, cfg.Settings = a.Model, withStored(nil, stored)
	l, err := listener.Open(cfg)
	if err != nil {
		return err
	}
	l.Close()
	return nil
}

type unusedView struct{ Type, Summary string }

// unusedKinds are the kinds of service the server offers that an owner has
// something to give, by name. One the app has already is offered all the
// same: it can be activated again.
func (a *App) unusedKinds() []unusedView {
	var out []unusedView
	seen := map[string]bool{}
	for typ, info := range infosByType() {
		if _, _, isEndpoint := endpoint.Lookup(typ); !isEndpoint {
			continue // a store the app's records are kept in, not a service data flows to
		}
		if info.Private || info.Planned || seen[info.Summary] || info.Summary == "" {
			continue // an operator's, not built yet, or another name of one listed (smtp, mail)
		}
		if !givenByAnOwner(info) {
			continue // nothing to configure: nothing to activate in advance
		}
		seen[info.Summary] = true
		out = append(out, unusedView{Type: typ, Summary: info.Summary})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Type < out[j].Type })
	return out
}

// serviceChoice carries out the page's forms that are not a service's own
// card: activating a service, and deactivating one. handled is false for
// another form.
func (a *App) serviceChoice(rq *request) (handled bool, anchor, msg string, err error) {
	f := rq.r.PostForm
	ctx := rq.ctx()
	switch f.Get("op") {
	case "activate":
		typ := f.Get("type")
		ok := false
		for _, k := range a.unusedKinds() {
			ok = ok || k.Type == typ
		}
		if !ok {
			return true, "", "", errStatus(http.StatusBadRequest, "That is not a service this server offers")
		}
		name := a.activatedName(typ)
		if err := a.storeSetting(ctx, rq.p.ID, activatedSettings, name, typ, false); err != nil {
			return true, "", "", err
		}
		a.syncSettings(ctx)
		return true, "svc-" + name, "Activated " + name + ". Give it its settings below; then ask your app developer to hook it up.", nil
	case "deactivate":
		name := f.Get("listener")
		if _, ok := a.activatedServices()[name]; !ok {
			return true, "", "", errStatus(http.StatusBadRequest, "That service was not activated here")
		}
		values, _ := storedSettings(ctx, a.Reg, a.cfg.TokenKey, a.log)
		for setting := range values[name] {
			if err := a.forgetSetting(ctx, name, setting); err != nil {
				return true, "", "", err
			}
		}
		if err := a.forgetSetting(ctx, activatedSettings, name); err != nil {
			return true, "", "", err
		}
		a.syncSettings(ctx)
		return true, "unused", "Deactivated " + name + ", and forgot its settings.", nil
	}
	return false, "", "", nil
}
