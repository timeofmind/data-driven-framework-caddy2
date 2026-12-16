package app

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/shop"
)

// ServiceReport is one of an app's services as its Service Configuration page
// has it: for whoever writes the app's routing (the app builder), so a service
// an admin set up before the routing named it is the one the routing names, and
// what an admin gave is never given again. It is read from the app's files and
// the settings stored in its database; no service is opened, and a secret's
// value is never read.
type ServiceReport struct {
	Name string `json:"name"`
	// Kind is its listener type.
	Kind string `json:"kind"`
	// Routed: the routing names it; Waiting: an owner activated it on the page
	// and the routing does not name it yet (nothing is sent to it).
	Routed  bool `json:"routed"`
	Waiting bool `json:"waiting,omitempty"`
	// Classes are the classes whose records flow to it.
	Classes []string `json:"classes,omitempty"`
	// Given are the settings an admin gave on the page; Values their values,
	// a secret's left out.
	Given  []string          `json:"given,omitempty"`
	Values map[string]string `json:"values,omitempty"`
	// Routing are the settings the routing file gives (an admin's value for
	// one of these is not used: the routing's wins).
	Routing []string `json:"routing,omitempty"`
	// Missing are the settings it does not open without that neither gives:
	// none, and it is ready.
	Missing []string `json:"missing,omitempty"`
}

// Services reports an app's services. dsn is the app's database, where the
// page keeps what admins give; "" takes it from the environment variable the
// routing names for it.
func Services(ctx context.Context, dir, dsn string) ([]ServiceReport, error) {
	man, err := LoadManifest(dir)
	if err != nil {
		return nil, err
	}
	files, err := man.ModelFiles()
	if err != nil {
		return nil, err
	}
	used, err := man.Uses.Model()
	if err != nil {
		return nil, fmt.Errorf("app.yaml: %w", err)
	}
	m, err := shop.Load(append(used, frameworkSources(files)...)...)
	if err != nil {
		return nil, err
	}
	rfiles := man.RoutingFiles()
	if len(rfiles) == 0 {
		return []ServiceReport{}, nil // the one database the server gives: no services
	}
	rt, err := routing.LoadUnresolved(rfiles...)
	if err != nil {
		return nil, err
	}
	// the listeners and routes the server adds, as a node has them (openRegistry)
	if err := shop.Route(rt, m); err != nil {
		return nil, err
	}
	if err := adminLinkRoute(rt, man.Name); err != nil {
		return nil, err
	}
	imageFetchRoute(rt)

	values, secrets, err := storedRaw(ctx, m, rt, dsn)
	if err != nil {
		return nil, err
	}
	infos := infosByType()
	activated := activatedOf(rt, values[activatedSettings])
	out := []ServiceReport{}
	for _, name := range configurableOf(rt, activated) {
		cfg, routed := rt.Listeners[name]
		if !routed {
			cfg = listener.Config{Name: name, Type: activated[name], Settings: map[string]string{}}
		}
		info := infos[cfg.Type]
		r := ServiceReport{Name: name, Kind: cfg.Type, Routed: routed, Waiting: !routed, Classes: flowsTo(rt, m, name)}
		merged := map[string]string{}
		for k, v := range values[name] {
			if v == "" {
				continue
			}
			r.Given = append(r.Given, k)
			if secrets[name][k] {
				merged[k] = "(given)"
				continue
			}
			merged[k] = v
			if r.Values == nil {
				r.Values = map[string]string{}
			}
			r.Values[k] = v
		}
		for k, v := range cfg.Settings {
			r.Routing = append(r.Routing, k)
			merged[k] = v
		}
		sort.Strings(r.Given)
		sort.Strings(r.Routing)
		providers, fixed := providersOf(info, cfg, merged)
		derived := len(info.Providers) > 0 && !fixed
		need := listenerSettings(info, derived)
		for _, p := range providers {
			if p.Use {
				need = append(need, providerSettings(info, p.Type, p.Name)...)
			}
		}
		for _, s := range need {
			if s.Required && merged[s.Name] == "" {
				r.Missing = append(r.Missing, s.Name)
			}
		}
		if derived && merged["providers"] == "" {
			r.Missing = append(r.Missing, "providers")
		}
		out = append(out, r)
	}
	return out, nil
}

// storedRaw reads the settings stored for the app's services as they are
// kept — a secret's sealed value is never opened, only known to be there.
func storedRaw(ctx context.Context, m *model.Model, rt *routing.Routing, dsn string) (map[string]map[string]string, map[string]map[string]bool, error) {
	values := map[string]map[string]string{}
	secrets := map[string]map[string]bool{}
	c := m.Class("FrameworkServiceSetting")
	if c == nil {
		return values, secrets, nil
	}
	route, ok := rt.RouteFor(c.RouteName())
	if !ok {
		return values, secrets, nil
	}
	store := rt.Listeners[route.Source]
	if dsn == "" {
		dsn = store.Settings["dsn"]
		if env, ok := strings.CutPrefix(dsn, "$"); ok {
			if dsn = os.Getenv(env); dsn == "" {
				return nil, nil, fmt.Errorf("the app's database is in %s, which is not set: set it, or give the database", env)
			}
		}
	}
	reg, err := runtime.Open(m, store.Type, dsn)
	if err != nil {
		return nil, nil, err
	}
	defer reg.Close()
	h, err := reg.Class(c.Name)
	if err != nil {
		return nil, nil, err
	}
	recs, err := h.ListSource(ctx, runtime.Query{Limit: 10000})
	if err != nil {
		if missingTable(err) {
			return values, secrets, nil // a database no node has prepared yet holds none
		}
		return nil, nil, err
	}
	for _, r := range recs {
		ln, st := r.String("listener"), r.String("setting")
		if values[ln] == nil {
			values[ln], secrets[ln] = map[string]string{}, map[string]bool{}
		}
		values[ln][st] = r.String("value")
		secrets[ln][st] = r.Bool("secret")
	}
	return values, secrets, nil
}

func missingTable(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "no such table") || strings.Contains(msg, "error 1146")
}

// flowsTo names the classes whose route flows to a listener.
func flowsTo(rt *routing.Routing, m *model.Model, name string) []string {
	var out []string
	for _, c := range m.StoredClasses() {
		route, ok := rt.RouteFor(c.RouteName())
		if !ok {
			continue
		}
		for _, d := range route.FlowsTo {
			if d.Listener == name {
				out = append(out, c.Name)
				break
			}
		}
	}
	return out
}
