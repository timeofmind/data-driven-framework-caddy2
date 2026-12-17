package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/layer/flow"
	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// logsListenerName is the routing's logs listener: an elasticsearch listener
// that adds to a stream — the one named logs, else the first by name. "":
// the app has no log store.
func logsListenerName(reg *runtime.Registry) string {
	if reg.Routing == nil {
		return ""
	}
	var names []string
	for name, cfg := range reg.Routing.Listeners {
		if cfg.Type == "elasticsearch" && strings.TrimSpace(cfg.Settings["role"]) == "append" {
			if name == "logs" {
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

// Logs: one of the admin area's own pages (the framework's docs/stats.md).
// Stats → Server and Waiting saves are the framework's admin package's pages;
// their paths are named here for the admin menu.
//
// Advanced → Logs searches the lines the app's nodes wrote to its log store.
// It is there when the routing has a logs listener — an elasticsearch
// listener that adds to a stream (role: append). The page's script asks
// logsAskPath, which puts one question to that listener (action: search) and
// answers what it said; nothing is kept in the app.

const (
	statsPath       = "/admin/stats" // the menu's own address: its first page
	statsServerPath = "/admin/stats/server"
	waitingPath     = "/admin/stats/waiting" // the admin package's pages
	logsPath        = "/admin/logs"
	logsPathTaken   = "/admin/_logs"
	logsAskPath     = "/_dd/logs"
)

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

// ---- Advanced → Logs ----

type logsPage struct {
	Ask     map[string]any // the log-lines component's data: where to ask
	Problem string
}

func (a *App) logsAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.logsPath); !ok {
		return err
	}
	pg := &logsPage{Ask: map[string]any{"url": a.url(logsAskPath)}}
	if err := a.Reg.Unconfigured(logsListenerName(a.Reg)); err != nil {
		pg.Problem = "The log is not set up yet: " + err.Error()
	}
	a.site.Render(a.webRequest(rq), "logs", "Logs", pg)
	return nil
}

// logsAsk puts the page's question to the logs listener and answers what it
// said: {entries}, each a distinct line, or {error} in words. A line about a
// record of the app's says where the Data Manager finds it.
func (a *App) logsAsk(rq *request) error {
	if err := a.asksAllowed(rq, a.logsPath); err != nil {
		return err
	}
	if rq.r.Method != http.MethodGet {
		return errStatus(http.StatusMethodNotAllowed, "This is read, not written")
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	q := rq.r.URL.Query()
	fields := map[string]any{"action": "search"}
	for _, k := range []string{"limit", "level", "q"} {
		if v := strings.TrimSpace(q.Get(k)); v != "" {
			fields[k] = v
		}
	}
	said := func(msg string) error { return writeJSON(rq, http.StatusOK, map[string]any{"error": msg}) }
	name := logsListenerName(a.Reg)
	if err := a.Reg.Unconfigured(name); err != nil {
		return said("The log is not set up yet: " + err.Error())
	}
	ctx, cancel := context.WithTimeout(rq.ctx(), 20*time.Second)
	defer cancel()
	reply, err := a.Reg.Ask(ctx, name, fields)
	if err != nil {
		f := runtime.FailureOf(err)
		if f != nil && (f.Cause == flow.Forbidden || f.Cause == flow.Unauthorized) {
			return said("This app's key may write to its log and may not read it yet.")
		}
		a.log.Warn("the log could not be read", "listener", name, "error", err)
		if f != nil && f.Message != "" {
			return said("The log could not be read: " + f.Message)
		}
		return said("The log could not be read just now.")
	}
	var entries []map[string]any
	if text, _ := reply["entries"].(string); text != "" {
		if err := json.Unmarshal([]byte(text), &entries); err != nil {
			return said("The log's answer could not be read.")
		}
	}
	for _, e := range entries {
		class, _ := e["class"].(string)
		sample, _ := e["sample"].(map[string]any)
		id, _ := sample["record_id"].(string)
		if u := a.dataRecordURL(class, id); u != "" {
			e["record_url"] = u
		}
	}
	if entries == nil {
		entries = []map[string]any{}
	}
	return writeJSON(rq, http.StatusOK, map[string]any{"entries": entries})
}

// dataRecordURL is the Data Manager's search for one record of the app's
// ("": no such class, a class of the framework's, or no id).
func (a *App) dataRecordURL(class, id string) string {
	if class == "" || id == "" || id == "0" || frameworkClass(class) || a.dataPath == "" {
		return ""
	}
	c := a.Reg.Model.Class(class)
	if c == nil || c.PKSlot() == nil {
		return ""
	}
	pk := c.PKSlot().Name
	return a.url(a.dataPath) + "?" + url.Values{"type": {c.Name}, "key": {pk}, "v." + pk: {id}}.Encode() + "#type-" + c.Name
}
