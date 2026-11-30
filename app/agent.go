package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/ux"
)

// Sales Agent: the admin page of an app that has the support window (the
// framework's support.html: a conversation a language model answers). The
// owner turns the agent on, chooses the pages it is on, and gives the
// language model's key — the llm services' own cards, held here rather
// than on Service Configuration, as Payment Checkout holds the processors.
//
// The agent is off until it is turned on: an app is built with it, and its
// owner decides whether visitors see it. An app whose owner had already set
// the language model up before this page existed keeps its agent on until
// they say otherwise. What is chosen is kept as the services' settings are,
// under _agent.

const (
	agentPath      = "/admin/agent"
	agentPathTaken = "/admin/_agent" // when the app has its own page at agentPath
	// agentSettings is the name the page's own settings are stored under:
	// enabled (on | off) and pages (the page names, comma-separated; none:
	// every page the app's files put the agent on).
	agentSettings = "_agent"
)

// supportViews are the names of the support window's two views.
var supportViews = map[string]bool{"conversation": true, "ask": true}

// agentPages are the app's pages that carry the support window, by name,
// sorted: where the page files put it. The admin's pages are never among them.
func agentPages(site *ux.Site) []*ux.Page {
	var out []*ux.Page
	for _, p := range site.Pages {
		if p.Shared || p.Access == "admin" {
			continue
		}
		for _, v := range p.Views {
			if supportViews[v.Name] {
				out = append(out, p)
				break
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// agentListeners are the llm services the page holds.
func (a *App) agentListeners() []string {
	var out []string
	for _, n := range a.configurable() {
		if a.Reg.Routing.Listeners[n].Type == "llm" {
			out = append(out, n)
		}
	}
	return out
}

func (a *App) agentValues() map[string]string {
	a.agentMu.Lock()
	defer a.agentMu.Unlock()
	return a.agentVals
}

func (a *App) setAgentValues(v map[string]string) {
	out := map[string]string{}
	for k, val := range v {
		out[k] = val
	}
	a.agentMu.Lock()
	a.agentVals = out
	a.agentMu.Unlock()
}

// agentEnabled: the owner turned the agent on — or never chose, and its
// language model was already set up (an app from before the switch).
func (a *App) agentEnabled() bool {
	switch a.agentValues()["enabled"] {
	case "on":
		return true
	case "off":
		return false
	}
	for _, n := range a.agentListeners() {
		if a.Reg.Unconfigured(n) == nil {
			return true
		}
	}
	return false
}

// agentOn is the framework's switch (webux.Options.SupportOn): the support
// window is shown on the page.
func (a *App) agentOn(page string) bool {
	if a.agentPath == "" { // no agent page: the page files alone decide
		return true
	}
	if !a.agentEnabled() {
		return false
	}
	chosen := strings.TrimSpace(a.agentValues()["pages"])
	if chosen == "" {
		return true
	}
	for _, p := range strings.Split(chosen, ",") {
		if p == page {
			return true
		}
	}
	return false
}

type agentPageOption struct {
	Name, Label, Path string
	On                bool
}

type agentClassOption struct {
	Name, Label, Count string
	Capped             int // how many are given, when there are more
	On                 bool
}

type agentPage struct {
	Guidance       string
	Classes        []agentClassOption
	Message, Error string
	NoKey          bool
	Action         string
	On, Limited    bool
	Problem        string // why the agent cannot answer yet ("": it can)
	Pages          []agentPageOption
	Services       []serviceView
}

func (a *App) agent(rq *request) error {
	if ok, err := a.adminSection(rq, a.agentPath); !ok {
		return err
	}
	pg := &agentPage{NoKey: len(a.cfg.TokenKey) == 0, Action: a.url(a.agentPath)}
	if rq.r.Method == http.MethodPost {
		rq.r.ParseForm()
		msg, err := a.saveAgent(rq)
		var he *httpError
		switch {
		case errors.As(err, &he):
			return err
		case err != nil:
			pg.Error = err.Error()
		default:
			http.Redirect(rq.w, rq.r, a.url(a.agentPath)+"?done="+url.QueryEscape(msg), http.StatusSeeOther)
			return nil
		}
	} else {
		pg.Message = rq.r.URL.Query().Get("done")
		// what another node saved — but not on the way back from this node's own
		// save, which a database that has not caught up yet would undo here
		if pg.Message == "" {
			a.syncSettings(rq.ctx())
		}
	}
	a.fillAgent(rq.ctx(), pg)
	a.site.Render(a.webRequest(rq), "agent", "Sales Agent", pg)
	return nil
}

func (a *App) fillAgent(ctx context.Context, pg *agentPage) {
	pg.On = a.agentEnabled()
	chosen := map[string]bool{}
	for _, p := range strings.Split(a.agentValues()["pages"], ",") {
		if p != "" {
			chosen[p] = true
		}
	}
	pg.Limited = len(chosen) > 0
	for _, p := range agentPages(a.Pages) {
		label := p.Name
		if p.Title != "" && !strings.Contains(p.Title, "{") {
			label = p.Title
		}
		pg.Pages = append(pg.Pages, agentPageOption{Name: p.Name, Label: label, Path: p.Path, On: chosen[p.Name]})
	}
	pg.Guidance = a.agentValues()["guidance"]
	ticked := map[string]bool{}
	for _, n := range a.agentChosenClasses() {
		ticked[n] = true
	}
	for _, n := range a.agentClassNames() {
		h := a.Reg.MustClass(n)
		opt := agentClassOption{Name: n, Label: h.Class.EffectiveLabel(), On: ticked[n]}
		if recs, more, err := a.agentRows(ctx, h); err == nil {
			opt.Count = fmt.Sprintf("%d", len(recs))
			if more {
				opt.Count, opt.Capped = "more than "+opt.Count, agentRowsPerClass
			}
		}
		pg.Classes = append(pg.Classes, opt)
	}
	held := map[string]bool{}
	for _, n := range a.agentListeners() {
		held[n] = true
		if err := a.Reg.Unconfigured(n); err != nil && pg.Problem == "" {
			pg.Problem = "give the language model's key below."
		}
	}
	for _, sv := range a.serviceViews(ctx) {
		if held[sv.Name] {
			pg.Services = append(pg.Services, sv)
		}
	}
}

// saveAgent saves the switch and the pages, or one llm service's card.
func (a *App) saveAgent(rq *request) (string, error) {
	f := rq.r.PostForm
	if f.Get("_agent") == "" { // a service's card
		name := f.Get("listener")
		ok := false
		for _, n := range a.agentListeners() {
			ok = ok || n == name
		}
		if !ok {
			return "", errStatus(http.StatusBadRequest, "No such service")
		}
		if err := a.saveService(rq, name); err != nil {
			var he *httpError
			if errors.As(err, &he) {
				return "", err
			}
			return "", fmt.Errorf("%s: %w", name, err)
		}
		if err := a.Reg.Unconfigured(name); err != nil {
			return fmt.Sprintf("Saved %s. It is still not configured: %v", name, err), nil
		}
		return fmt.Sprintf("Saved %s: the language model is set up.", name), nil
	}
	enabled := "off"
	if f.Get("enabled") == "on" {
		enabled = "on"
	}
	known := map[string]bool{}
	for _, p := range agentPages(a.Pages) {
		known[p.Name] = true
	}
	var pages []string
	for _, p := range f["page"] {
		if known[p] {
			pages = append(pages, p)
		}
	}
	sort.Strings(pages)
	if len(pages) == len(known) {
		pages = nil // every page: no limit, so a page added later has it too
	}
	guidance := strings.TrimSpace(f.Get("guidance"))
	if r := []rune(guidance); len(r) > agentGuidanceMax {
		guidance = string(r[:agentGuidanceMax])
	}
	offered := map[string]bool{}
	for _, n := range a.agentClassNames() {
		offered[n] = true
	}
	var classes []string
	for _, c := range f["class"] {
		if offered[c] {
			classes = append(classes, c)
		}
	}
	sort.Strings(classes)
	chosen := strings.Join(classes, ",")
	if chosen == "" {
		chosen = agentNoClasses // none, chosen: not the default
	}
	next := map[string]string{"enabled": enabled, "pages": strings.Join(pages, ","), "guidance": guidance, "classes": chosen}
	for _, k := range []string{"enabled", "pages", "guidance", "classes"} {
		if next[k] == "" {
			if err := a.forgetSetting(rq.ctx(), agentSettings, k); err != nil {
				return "", err
			}
			continue
		}
		if err := a.storeSetting(rq.ctx(), rq.p.ID, agentSettings, k, next[k], false); err != nil {
			return "", err
		}
	}
	a.setAgentValues(next)
	switch {
	case enabled == "off":
		return "The agent is off: no page shows it.", nil
	case len(pages) == 0:
		return "The agent is on, on every page it is offered on.", nil
	}
	return fmt.Sprintf("The agent is on, on %d page(s).", len(pages)), nil
}
