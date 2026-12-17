package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/layer"
	"github.com/timeofmind/data-driven-framework-go/layer/flow"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// Service Configuration is the framework's admin package's page (its docs/
// service-configuration.md): the listeners' settings are the rows of its
// DdServiceSetting, which every node opens the listeners with. What is left
// here, until Payment Checkout, the Sales Agent, DNS, Google and sign-in are
// packages (H4 of the framework's app-features-as-yaml.md), is what those
// pages of the handler's keep in the same rows — their own settings under
// made-up names (_checkout, _agent, _google_search), and a listener's that
// they set — and the cards they draw of their services.

const servicesPath = "/admin/services"

// serviceView is one listener on the page: its own settings, and — for a
// listener type working through providers (a language model's APIs, a
// shipping listener's carriers) — a card per provider.
type serviceView struct {
	Name, Type, Summary string
	Problem             string // why it is not open; "" when it is
	Fixed               []fixedSetting
	Fields              []ux.FormField // the mandatory settings, shown
	Advanced            []ux.FormField // the others, folded under "Advanced"
	AdvancedOpen        bool           // one of them is set: the fold starts open
	Providers           []providerView
	// ProvidersFixed: the routing file names the providers in use; the
	// cards are those. Otherwise the cards are every kind the type offers,
	// and the admin ticks the ones in use.
	ProvidersFixed bool
	// Waiting: an owner activated it and the routing does not name it yet —
	// nothing is sent to it until the app developer hooks it up.
	Waiting bool
}

// providerView is one provider's card: its name (the prefix of its
// settings), its kind, whether it is in use and in what order.
type providerView struct {
	Name, Type, Summary string
	Currencies          string // a payment processor's currencies, for the card
	Countries           string // the countries its accounts may be in (Payment Checkout)
	Unknown             bool   // a kind the listener type does not offer
	Use                 bool
	Rank                int
	Fixed               []fixedSetting
	Fields              []ux.FormField
	Advanced            []ux.FormField
	AdvancedOpen        bool
}

type fixedSetting struct{ Name, Value string }

// currenciesText is a provider's currencies as the card shows them: the
// codes, then the note; "" when the directory says nothing.
func currenciesText(p *flow.Provider) string {
	s := strings.Join(p.Currencies, ", ")
	if p.CurrenciesNote != "" {
		if s != "" {
			s += " — "
		}
		s += p.CurrenciesNote
	}
	if s == "" {
		return ""
	}
	return "Currencies: " + s
}

func (a *App) settingsClass() *runtime.Handle { return a.Reg.MustClass(settingsClassName) }

// settingsClassName is the admin package's class of the listeners'
// settings, one row per listener and setting (settings_rows).
const settingsClassName = "DdServiceSetting"

// configurable names the services the handler's pages hold cards of,
// sorted: the routing's destinations (not a source — a source's settings
// are the routing file's) whose type is public in the directory.
func (a *App) configurable() []string {
	return configurableOf(a.Reg.Routing)
}

// configurableOf is configurable for a routing.
func configurableOf(rt *routing.Routing) []string {
	sources := map[string]bool{}
	for _, r := range rt.Routes {
		sources[r.Source] = true
	}
	infos := infosByType()
	var out []string
	for name, cfg := range rt.Listeners {
		if sources[name] {
			continue
		}
		if info, ok := infos[cfg.Type]; !ok || info.Private || cfg.Type == signinType || cfg.Type == googleType { // signin and google have their own pages
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// providersOf lists a listener's provider cards: the providers the routing
// file names (each of its kind), or, when it names none, every kind the
// type offers under its own name — in use when the (stored) providers
// setting lists it, ranked by its place there.
func providersOf(info flow.Info, cfg flow.Config, settings map[string]string) ([]providerView, bool) {
	if len(info.Providers) == 0 {
		return nil, false
	}
	if _, fixed := cfg.Settings["providers"]; fixed {
		var out []providerView
		for _, np := range info.ProvidersOf(settings) {
			pv := providerView{Name: np.Name, Type: np.Type, Use: true}
			if np.Provider != nil {
				pv.Summary, pv.Currencies = np.Provider.Summary, currenciesText(np.Provider)
			} else {
				pv.Unknown = true
			}
			out = append(out, pv)
		}
		return out, true
	}
	inUse := map[string]int{}
	for i, n := range flow.ProviderNames(settings["providers"]) {
		inUse[n] = i + 1
	}
	var out []providerView
	for _, p := range info.Providers {
		pv := providerView{Name: p.Type, Type: p.Type, Summary: p.Summary, Currencies: currenciesText(&p)}
		if r, ok := inUse[p.Type]; ok {
			pv.Use, pv.Rank = true, r
		}
		out = append(out, pv)
	}
	return out, false
}

// providerSettings are a provider's settings under its name: stripe's
// secret_key is the listener's stripe_secret_key.
func providerSettings(info flow.Info, kind, name string) []flow.Setting {
	p := info.Provider(kind)
	if p == nil {
		return nil
	}
	out := make([]flow.Setting, 0, len(p.Settings))
	for _, s := range p.Settings {
		s.Name = name + "_" + s.Name
		out = append(out, s)
	}
	return out
}

// listenerSettings are the listener-wide settings offered as fields: all
// of the type's own, less providers when the cards decide it.
func listenerSettings(info flow.Info, derived bool) []flow.Setting {
	var out []flow.Setting
	for _, s := range info.Settings {
		if s.Operator {
			continue // the operator's to give, in the routing file: never on a page
		}
		if derived && s.Name == "providers" {
			continue
		}
		out = append(out, s)
	}
	return out
}

func infosByType() map[string]flow.Info {
	out := map[string]flow.Info{}
	for _, i := range layer.Infos(false) {
		out[i.Type] = i
	}
	return out
}

// storedSettings reads what admins stored for every listener, a secret
// opened, and which of them are secrets. A table not there yet (a database before its
// first Prepare) reads as nothing stored.
func storedSettings(ctx context.Context, reg *runtime.Registry, tokenKey []byte, log *slog.Logger) (map[string]map[string]string, map[string]map[string]bool) {
	return storedSettingsFrom(ctx, reg, tokenKey, log, false)
}

// storedSettingsFrom reads the stored settings from the database as it is
// now (another process sharing it may have saved them), or, with memory,
// from the data view: where a setting saved on another node of the cluster
// is as soon as it reaches this one, before the database has it.
func storedSettingsFrom(ctx context.Context, reg *runtime.Registry, tokenKey []byte, log *slog.Logger, memory bool) (map[string]map[string]string, map[string]map[string]bool) {
	values := map[string]map[string]string{}
	secrets := map[string]map[string]bool{}
	h, err := reg.Class(settingsClassName)
	if err != nil {
		return values, secrets
	}
	list := h.ListSource
	if memory && reg.View != nil {
		list = h.List
	}
	recs, err := list(ctx, runtime.Query{Limit: 10000})
	if err != nil {
		return values, secrets
	}
	for _, r := range recs {
		ln, st := r.String("listener"), r.String("setting")
		if values[ln] == nil {
			values[ln] = map[string]string{}
			secrets[ln] = map[string]bool{}
		}
		v := r.String("value")
		if sv := r.String("secret_value"); sv != "" {
			opened, err := reg.Unseal(sv)
			if err != nil {
				log.Error("a stored service setting cannot be read", "listener", ln, "setting", st, "error", err)
				continue
			}
			v = opened
			secrets[ln][st] = true
		}
		values[ln][st] = v
	}
	return values, secrets
}

// settingsEvery is how often a node reads the stored settings again by
// itself: for a preview sharing the app's database, which is no node of its
// cluster and is told of no change.
var settingsEvery = 30 * time.Second

// watchSettings keeps what the handler's pages read of the stored settings
// current on this node: as a saved setting reaches it (the data view's
// notice, its own or a peer's), and on the timer for a preview sharing the
// database. The listeners themselves the framework opens with the rows.
func (a *App) watchSettings() {
	t := time.NewTicker(settingsEvery)
	defer t.Stop()
	var notices <-chan runtime.Notice
	if a.Reg.View != nil {
		ch, stop := a.Reg.View.Watch(64)
		defer stop()
		notices = ch
	}
	for {
		select {
		case <-a.bg.Done():
			return
		case <-t.C:
			a.syncSettings(a.bg)
		case n := <-notices:
			if n.Lost || n.Class == settingsClassName {
				a.syncSettingsFrom(a.bg, true)
			}
		}
	}
}

// syncSettings reads the handler's pages' own settings again.
func (a *App) syncSettings(ctx context.Context) { a.syncSettingsFrom(ctx, false) }

// syncSettingsFrom is syncSettings with the settings read from memory: for
// a saved setting that has just reached this node, which the database may
// not have yet.
func (a *App) syncSettingsFrom(ctx context.Context, memory bool) {
	a.settingsMu.Lock()
	defer a.settingsMu.Unlock()
	values, _ := storedSettingsFrom(ctx, a.Reg, a.cfg.TokenKey, slog.New(slog.DiscardHandler), memory)
	a.setGoogleSearchValues(values[googleSearchSettings])
}

// serviceViews builds the page's sections from the routing, the directory
// and what is stored.
func (a *App) serviceViews(ctx context.Context) []serviceView {
	infos := infosByType()
	values, secrets := storedSettings(ctx, a.Reg, a.cfg.TokenKey, a.log)
	var out []serviceView
	for _, name := range a.configurable() {
		cfg := a.Reg.Routing.Listeners[name]
		info := infos[cfg.Type]
		sv := serviceView{Name: name, Type: cfg.Type, Summary: info.Summary}
		if err := a.Reg.Unconfigured(name); err != nil {
			sv.Problem = err.Error()
		}
		merged := a.Reg.Settings(name)
		providers, fixed := providersOf(info, cfg, merged)
		sv.ProvidersFixed = fixed
		derived := len(info.Providers) > 0 && !fixed
		own := listenerSettings(info, derived)
		known := map[string]bool{}
		for _, s := range own {
			known[s.Name] = true
		}
		for i := range providers {
			for _, s := range providerSettings(info, providers[i].Type, providers[i].Name) {
				known[s.Name] = true
			}
		}
		// What the routing file gives, shown fixed: with the listener, or
		// on its provider's card.
		var fixedNames []string
		for k := range cfg.Settings {
			fixedNames = append(fixedNames, k)
		}
		sort.Strings(fixedNames)
		for _, k := range fixedNames {
			v := cfg.Settings[k]
			if strings.Contains(k, "key") || strings.Contains(k, "secret") || strings.Contains(k, "password") || strings.Contains(k, "token") || k == "dsn" {
				v = "(set)"
			}
			if derived && k == "providers" {
				continue
			}
			placed := false
			for i := range providers {
				if strings.HasPrefix(k, providers[i].Name+"_") {
					providers[i].Fixed = append(providers[i].Fixed, fixedSetting{Name: k, Value: v})
					placed = true
					break
				}
			}
			if !placed {
				sv.Fixed = append(sv.Fixed, fixedSetting{Name: k, Value: v})
			}
		}
		sv.Fields, sv.Advanced, sv.AdvancedOpen = fieldsFor(own, cfg.Settings, values[name], secrets[name])
		for i := range providers {
			providers[i].Fields, providers[i].Advanced, providers[i].AdvancedOpen = fieldsFor(providerSettings(info, providers[i].Type, providers[i].Name), cfg.Settings, values[name], secrets[name])
			if derived {
				optionalUnlessUsed(providers[i].Fields, providers[i].Name)
			}
		}
		if derived {
			// The ones in use first, in their order; then the rest as the
			// directory lists them — a long list reads from what matters.
			sort.SliceStable(providers, func(i, j int) bool {
				if providers[i].Use != providers[j].Use {
					return providers[i].Use
				}
				return providers[i].Use && providers[i].Rank < providers[j].Rank
			})
		}
		sv.Providers = providers
		out = append(out, sv)
	}
	return out
}

// fieldsFor makes the form fields of settings not given by the routing
// file: a stored plain value shown, a stored secret never — blank keeps it,
// a checkbox forgets it.
//
// The mandatory settings come first; the others (a model preference, a timeout,
// a bucket the app may do without) are returned apart, for the page to fold
// under "Advanced" so a first look shows only what must be given. open says
// one of the others holds a value, so the fold is not closed over it.
func fieldsFor(settings []flow.Setting, inRouting map[string]string, values map[string]string, secrets map[string]bool) (main, advanced []ux.FormField, open bool) {
	current := func(name string) string { // a setting's value as the page starts: stored, routed, else its default
		if v, ok := inRouting[name]; ok {
			return v
		}
		if v := values[name]; v != "" {
			return v
		}
		for _, o := range settings {
			if o.Name == name {
				if o.Default != "" {
					return o.Default
				}
				if len(o.Choices) > 0 {
					return o.Choices[0].Value
				}
			}
		}
		return ""
	}
	for _, s := range settings {
		out := &main
		if !s.Required {
			out = &advanced
		}
		if _, fixed := inRouting[s.Name]; fixed {
			continue
		}
		help := s.Doc
		if s.Default != "" {
			help = strings.TrimRight(help, ".") + ". Default: " + s.Default + "."
		}
		f := ux.FormField{Name: "s_" + s.Name, Label: s.Name, Type: "text", Required: s.Required, Help: help, Placeholder: s.Default}
		if s.Multiline {
			f.Type = "textarea"
		}
		if len(s.Choices) > 0 {
			// one of a few: a select, and the fields of the other choices hidden
			f.Type, f.Placeholder = "select", ""
			cur := current(s.Name)
			for _, c := range s.Choices {
				f.Options = append(f.Options, ux.Option{Value: c.Value, Label: c.Label, Selected: c.Value == cur})
			}
		}
		if name, vals, ok := strings.Cut(s.ShownWhen, "="); ok {
			f.ShowIf = "s_" + name + "=" + vals
			f.Hidden = true
			for _, v := range strings.Split(vals, ",") {
				if strings.TrimSpace(v) == current(name) {
					f.Hidden = false
				}
			}
		}
		stored, isStored := values[s.Name]
		if s.Secret {
			if !s.Multiline {
				f.Type = "password"
			}
			f.Required = false // blank keeps what is stored
			if isStored && secrets[s.Name] {
				f.Help = "Stored. Leave blank to keep it. " + help
				f.Placeholder = "••••••••"
			} else if s.Required {
				f.Help = "Required. " + help
			}
		} else if isStored {
			f.Value = stored
		}
		if !s.Required && isStored && (stored != "" || secrets[s.Name]) && !(len(s.Choices) > 0 && stored == current(s.Name) && stored == s.Default) {
			open = true
		}
		*out = append(*out, f)
		if s.Secret && isStored {
			cl := ux.FormField{Name: "clear_" + s.Name, Label: "Forget the stored " + s.Name, Type: "checkbox", ShowIf: f.ShowIf, Hidden: f.Hidden}
			*out = append(*out, cl)
		}
	}
	return main, advanced, open
}

// optionalUnlessUsed: a provider the admin may leave unticked asks for
// nothing in the browser — its mandatory settings are mandatory only for
// using it, and a form must save with a provider left empty (a browser would
// refuse the whole form for a field of a provider not in use, hidden).
// The listener says what a ticked provider lacks when it opens.
func optionalUnlessUsed(fields []ux.FormField, provider string) {
	for i := range fields {
		f := &fields[i]
		if f.Type == "checkbox" {
			continue
		}
		f.Help = "Required to use " + provider + ". " + strings.TrimPrefix(f.Help, "Required. ")
		f.Required = false
	}
}

// saveService stores a listener's posted settings and opens it again with
// them. An error that is not an httpError is shown on the page.
func (a *App) saveService(rq *request, name string) error { return a.saveServiceExcept(rq, name, nil) }

// saveServiceExcept saves a service's card, leaving the settings in except
// as they are (another part of the page holds them: Payment Checkout's
// store keeps a payment listener's currency).
func (a *App) saveServiceExcept(rq *request, name string, except map[string]bool) error {
	infos := infosByType()
	cfg, ok := a.Reg.Routing.Listeners[name]
	if !ok {
		return errStatus(http.StatusBadRequest, "No such service")
	}
	found := false
	for _, n := range a.configurable() {
		found = found || n == name
	}
	if !found {
		return errStatus(http.StatusBadRequest, "That service is not configured on this page")
	}
	info := infos[cfg.Type]
	f := rq.r.PostForm
	ctx := rq.ctx()
	merged := a.Reg.Settings(name)

	providers, fixed := providersOf(info, cfg, merged)
	derived := len(info.Providers) > 0 && !fixed
	settings := listenerSettings(info, derived)
	for i := range providers {
		settings = append(settings, providerSettings(info, providers[i].Type, providers[i].Name)...)
	}
	// What this save changed: a stored write reaches the database through the
	// change log, so a read of it straight after may not see it yet; the
	// reopen below takes these over what it reads (nil: forgotten).
	changed := map[string]*string{}
	keep := func(setting, v string) { changed[setting] = &v }
	for _, s := range settings {
		if _, inRouting := cfg.Settings[s.Name]; inRouting || except[s.Name] {
			continue
		}
		v := strings.TrimSpace(f.Get("s_" + s.Name))
		switch {
		case s.Secret && f.Get("clear_"+s.Name) == "1":
			if err := a.forgetSetting(ctx, name, s.Name); err != nil {
				return err
			}
			changed[s.Name] = nil
		case s.Secret && v == "":
			// blank keeps what is stored
		case v == "":
			if err := a.forgetSetting(ctx, name, s.Name); err != nil {
				return err
			}
			changed[s.Name] = nil
		default:
			if err := a.storeSetting(ctx, rq.p.ID, name, s.Name, v, s.Secret); err != nil {
				return err
			}
			keep(s.Name, v)
		}
	}
	if derived {
		// The providers in use are the cards ticked, in the order given
		// (then the directory's).
		type pick struct {
			name string
			rank int
			i    int
		}
		var picks []pick
		for i, p := range providers {
			if f.Get("use_"+p.Name) != "1" {
				continue
			}
			r, _ := strconv.Atoi(strings.TrimSpace(f.Get("rank_" + p.Name)))
			if r <= 0 {
				r = 1000 + i
			}
			picks = append(picks, pick{p.Name, r, i})
		}
		sort.SliceStable(picks, func(i, j int) bool { return picks[i].rank < picks[j].rank })
		var names []string
		for _, p := range picks {
			names = append(names, p.name)
		}
		if len(names) == 0 {
			if err := a.forgetSetting(ctx, name, "providers"); err != nil {
				return err
			}
			changed["providers"] = nil
		} else if err := a.storeSetting(ctx, rq.p.ID, name, "providers", strings.Join(names, ", "), false); err != nil {
			return err
		} else {
			keep("providers", strings.Join(names, ", "))
		}
	}
	// The stored settings are the truth: the destination opens with them,
	// or is left waiting with the reason, which the page shows.
	values, _ := storedSettings(ctx, a.Reg, a.cfg.TokenKey, a.log)
	if err := a.reopen(ctx, name, withChanges(values[name], changed)); err != nil {
		a.log.Warn("a service does not open with its settings", "listener", name, "by", rq.p.ID, "error", err)
		return nil
	}
	a.log.Info("a service was configured", "listener", name, "by", rq.p.ID)
	return nil
}

// withChanges is the stored settings read back with a save's own changes
// over them: what it stored, and nothing of what it forgot.
func withChanges(stored map[string]string, changed map[string]*string) map[string]string {
	out := map[string]string{}
	for k, v := range stored {
		out[k] = v
	}
	for k, v := range changed {
		if v == nil {
			delete(out, k)
		} else {
			out[k] = *v
		}
	}
	return out
}

func (a *App) storeSetting(ctx context.Context, by int64, name, setting, value string, secret bool) error {
	h, err := a.Reg.Class(settingsClassName)
	if err != nil {
		return fmt.Errorf("%s cannot be kept: the app has no admin area (no accounts)", setting)
	}
	rec, err := h.First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", name), runtime.Eq("setting", setting)}})
	if errors.Is(err, runtime.ErrNotFound) {
		rec = h.New(map[string]any{"listener": name, "setting": setting})
	} else if err != nil {
		return err
	}
	// a secret is kept sealed by the framework (a secret slot), never in the open column
	if secret {
		rec.Values["value"], rec.Values["secret_value"] = nil, value
	} else {
		rec.Values["value"], rec.Values["secret_value"] = value, nil
	}
	rec.Values["secret"] = secret
	if err := h.Save(ctx, rec); err != nil {
		if errors.Is(err, runtime.ErrNoSealKey) {
			return fmt.Errorf("%s cannot be kept: %w (the server needs a token_key_file)", setting, err)
		}
		return err
	}
	return nil
}

func (a *App) forgetSetting(ctx context.Context, name, setting string) error {
	h := a.settingsClass()
	rec, err := h.First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", name), runtime.Eq("setting", setting)}})
	if errors.Is(err, runtime.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	return h.Delete(ctx, rec.ID())
}

// redactFor takes a listener's secrets — its own and its providers' — out of
// a message about it (a service's answer that repeats the key it was
// given), so no key reaches a page or the log.
func (a *App) redactFor(name string, msg string) string {
	own := map[string]string{}
	settings := a.Reg.Settings(name)
	info := infosByType()[a.Reg.Routing.Listeners[name].Type]
	for _, st := range info.Settings {
		if st.Secret {
			own[st.Name] = settings[st.Name]
		}
	}
	for _, np := range info.ProvidersOf(settings) {
		if np.Provider == nil {
			continue
		}
		for _, st := range np.Provider.Settings {
			if st.Secret {
				own[np.Name+"_"+st.Name] = settings[np.Name+"_"+st.Name]
			}
		}
	}
	for _, v := range own {
		if len(v) >= 6 {
			msg = strings.ReplaceAll(msg, v, "(the key you gave)")
		}
	}
	return msg
}
