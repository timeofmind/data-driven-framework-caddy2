package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-listeners/endpoint"
)

// Stats and Logs: two of the admin area's own pages (the framework's
// docs/stats.md).
//
// Stats → Server shows how the app's nodes and the data they hold in memory
// are doing. Now: the page's script asks statsNowPath, which asks every node
// at once through the node link (Registry.FiguresNow) and answers their
// figures as they are; the script draws a card per node and adds the Totals.
// By the hour: each node keeps a summary of its own hours as a record of a
// framework class (FrameworkNodeHour), and says the same on the routing layer
// under the name hours for whoever registered for it (a log store, beside
// errors). The server adds nothing up and draws no card.
//
// Advanced → Logs searches the lines the app's nodes wrote to its log store.
// It is there when the routing has a logs listener — an elasticsearch
// listener that adds to a stream (role: append). The page's script asks
// logsAskPath, which puts one question to that listener (action: search) and
// answers what it said; nothing is kept in the app.

const (
	statsPath        = "/admin/stats" // the menu's own address: its first page
	statsServerPath  = "/admin/stats/server"
	statsServerTaken = "/admin/_stats/server" // when the app has its own page there
	statsNowPath     = "/_dd/stats/now"
	logsPath         = "/admin/logs"
	// Stats → Waiting saves (the framework's docs/waiting-saves.md): every
	// app's, at the Services level; the page asks waitingAskPath.
	waitingPath      = "/admin/stats/waiting"
	waitingPathTaken = "/admin/_stats/waiting" // when the app has its own page there
	waitingAskPath   = "/_dd/waiting"
	logsPathTaken    = "/admin/_logs"
	logsAskPath      = "/_dd/logs"
	// hoursRoute is the name a node's hour is put on the routing layer under.
	hoursRoute = "hours"
	// hoursShown is how far back the Server page draws; hoursKept how long
	// an hour is kept.
	hoursShown = 30 * 24 * time.Hour
	hoursKept  = 90 * 24 * time.Hour
)

func (a *App) nodeHours() *runtime.Handle { return a.Reg.MustClass("FrameworkNodeHour") }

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

// ---- Stats → Server ----

type statsPage struct {
	Now       map[string]any // the node-stats component's data: where to ask, how often
	Hours     map[string]any // the node-hours component's data: the hours kept
	HoursNote string
}

func (a *App) statsAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.statsPath); !ok {
		return err
	}
	pg := &statsPage{Now: map[string]any{"url": a.url(statsNowPath), "every": 15}}
	if a.waitingPath != "" && rq.p.AdminAllowed(a.sectionLevel(a.waitingPath)) {
		pg.Now["waiting"] = a.url(a.waitingPath) // the count opens the page that lists them
	}
	hours, err := a.hoursSince(rq.ctx(), time.Now().Add(-hoursShown))
	switch {
	case err != nil:
		a.log.Warn("the nodes' hours could not be read", "error", err)
		pg.HoursNote = "The hours kept could not be read just now."
	case len(hours) == 0:
		pg.HoursNote = "Each node keeps a summary of every hour as it ends. None has ended since this app began keeping them."
	}
	pg.Hours = map[string]any{"hours": hours}
	a.site.Render(a.webRequest(rq), "stats", "Server", pg)
	return nil
}

// hoursSince are the hours kept from a moment on, the oldest first, each as
// its values.
func (a *App) hoursSince(ctx context.Context, from time.Time) ([]map[string]any, error) {
	recs, err := a.nodeHours().List(ctx, runtime.Query{
		Where: []runtime.Cond{{Field: "hour", Op: ">=", Value: from.UTC().Format(timeLayout)}}, OrderBy: "hour asc"})
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(recs))
	for _, r := range recs {
		row := map[string]any{}
		for k, v := range r.Values {
			if k != "id" && k != "created_at" {
				row[k] = v
			}
		}
		out = append(out, row)
	}
	return out, nil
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

// statsNow answers every node as it is now.
func (a *App) statsNow(rq *request) error {
	if err := a.asksAllowed(rq, a.statsPath); err != nil {
		return err
	}
	if rq.r.Method != http.MethodGet {
		return errStatus(http.StatusMethodNotAllowed, "This is read, not written")
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	return writeJSON(rq, http.StatusOK, map[string]any{"nodes": a.Reg.FiguresNow(rq.ctx())})
}

// keepHours samples the node once a minute and, as each hour ends, keeps its
// summary: a record of FrameworkNodeHour, and the same on the routing layer
// for whoever registered for hours. Every node keeps its own. Hours older
// than hoursKept are deleted as one is kept, by whichever node comes to them.
func (a *App) keepHours(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	a.Reg.SampleHour(time.Now())
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if h := a.Reg.SampleHour(now); h != nil {
				a.keepHour(ctx, h)
			}
		}
	}
}

func (a *App) keepHour(ctx context.Context, h *runtime.NodeHour) {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	values := h.Values()
	hours := a.nodeHours()
	if err := hours.Save(ctx, hours.New(values)); err != nil {
		// one node, one hour: an hour said twice (a clock set back) is kept once
		a.log.Warn("a node's hour could not be kept", "node", h.Node, "hour", values["hour"], "error", err)
	}
	if a.cfg.Staging == "" && a.Reg.Routing != nil && len(a.Reg.Routing.Emits[hoursRoute]) > 0 {
		line := map[string]any{"kind": "hour", "level": "info", "message": "a node's hour", "@timestamp": h.Hour.Add(time.Hour).UTC().Format(time.RFC3339)}
		for k, v := range values {
			line[k] = v
		}
		if err := a.Reg.Push(ctx, hoursRoute, line); err != nil {
			a.log.Warn("a node's hour could not be handed to those registered for hours", "error", err)
		}
	}
	old, err := hours.List(ctx, runtime.Query{Where: []runtime.Cond{{Field: "hour", Op: "<", Value: time.Now().Add(-hoursKept).UTC().Format(timeLayout)}}, Limit: 500})
	if err != nil {
		return
	}
	for _, r := range old {
		if err := hours.Delete(ctx, r.ID()); err != nil && !errors.Is(err, runtime.ErrNotFound) {
			a.log.Warn("an old hour could not be deleted", "id", r.ID(), "error", err)
			return
		}
	}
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
		if f != nil && (f.Cause == endpoint.Forbidden || f.Cause == endpoint.Unauthorized) {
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

// ---- Stats → Waiting saves ----

type waitingPage struct {
	Waiting map[string]any // the waiting-saves component's data: where to ask
}

func (a *App) waitingAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.waitingPath); !ok {
		return err
	}
	a.site.Render(a.webRequest(rq), "waiting", "Waiting saves", &waitingPage{Waiting: map[string]any{"url": a.url(waitingAskPath)}})
	return nil
}

// waitingAsk answers the page: GET, every node's waiting and parked saves
// (each record with where it opens in the Data Manager); POST, an action on
// one (action, node, listener, entry or position), done by the node that
// holds it.
func (a *App) waitingAsk(rq *request) error {
	if err := a.asksAllowed(rq, a.waitingPath); err != nil {
		return err
	}
	rq.w.Header().Set("Cache-Control", "no-store")
	switch rq.r.Method {
	case http.MethodGet:
		nodes := a.Reg.WaitingNow(rq.ctx())
		for i := range nodes {
			for j := range nodes[i].Waiting {
				for k := range nodes[i].Waiting[j].Records {
					rec := &nodes[i].Waiting[j].Records[k]
					rec.URL = a.dataRecordURL(rec.Class, rec.ID)
				}
			}
		}
		return writeJSON(rq, http.StatusOK, map[string]any{"nodes": nodes})
	case http.MethodPost:
		f := rq.r.PostFormValue
		action, name := f("action"), f("listener")
		pos, _ := strconv.ParseInt(f("position"), 10, 64)
		if name == "" || (action != runtime.ActDrop && action != runtime.ActRetry && action != runtime.ActReplay && action != runtime.ActForget) {
			return errStatus(http.StatusBadRequest, "Say what to do (drop, retry, replay or forget) and to which listener's save")
		}
		if err := a.Reg.SaveAction(rq.ctx(), f("node"), action, name, f("entry"), pos, rq.p.Name); err != nil {
			return errStatus(http.StatusUnprocessableEntity, err.Error())
		}
		said := map[string]string{runtime.ActDrop: "Dropped: it will not be sent to " + name + ".", runtime.ActRetry: name + " is trying it again now.",
			runtime.ActReplay: "Replayed: " + name + " took it.", runtime.ActForget: "Dropped: it will not be sent to " + name + "."}[action]
		return writeJSON(rq, http.StatusOK, map[string]any{"said": said})
	}
	return errStatus(http.StatusMethodNotAllowed, "GET or POST")
}
