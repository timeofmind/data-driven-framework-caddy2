package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-listeners/cloudflare"
)

// DNS: the admin page of an app keeping its domain's DNS at Cloudflare. A
// cloudflare listener no class is routed to — a live app's routing/dns.yaml,
// which the builder adds at publish — is the zone itself. The admin area's
// DNS section is there from the start: until Cloudflare takes a zone's
// settings the page says how to set the domain up there and asks for the zone
// and its API token itself (kept sealed where Service Configuration keeps
// them); once it does, the page shows the zone's records as Cloudflare holds
// them (read on every visit) and changes them there directly.
//
// The listener's `records` are what the app needs in the zone (its mail's
// SPF and DKIM, its domain's address). The leader puts each in place once
// the token works, and notes it (FrameworkDnsAdded, dd_dns_added), so a
// record an admin deleted since is not added back but offered on the page.
//
// An app routing a class of its own to a cloudflare listener (records it
// keeps itself) has no DNS page, the listener being the app's, unless that
// listener also names `records`: the builder's, for the app's domains.

const (
	dnsPath      = "/admin/dns"
	dnsPathTaken = "/admin/_dns"
	dnsEvery     = 10 * time.Minute
)

// dnsTypes are the types the page's form offers.
var dnsTypes = []string{"A", "AAAA", "CNAME", "TXT", "MX", "SRV", "CAA", "NS"}

func (a *App) dnsAdded() *runtime.Handle { return a.Reg.MustClass("FrameworkDnsAdded") }

// dnsListenerNames are the routing's cloudflare listeners no class is routed
// to, and those that name `records`, sorted.
func dnsListenerNames(reg *runtime.Registry) []string {
	if reg.Routing == nil {
		return nil
	}
	used := map[string]bool{}
	for _, rt := range reg.Routing.Routes {
		used[rt.Source] = true
		for _, d := range rt.FlowsTo {
			used[d.Listener] = true
		}
	}
	var out []string
	for name, cfg := range reg.Routing.Listeners {
		// and one the app routes its own records to, once the builder names the
		// records the app needs there too (its domains' CNAMEs)
		if cfg.Type == cloudflare.Type && (!used[name] || strings.TrimSpace(cfg.Settings["records"]) != "") {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// dnsState is what this node last learnt of each zone: nil for a token that
// works, else why not.
type dnsState struct {
	mu   sync.Mutex
	errs map[string]error
	kick chan struct{}
}

func (a *App) dnsSet(name string, err error) {
	a.dns.mu.Lock()
	was, known := a.dns.errs[name]
	a.dns.errs[name] = err
	a.dns.mu.Unlock()
	if err == nil && (!known || was != nil) {
		// A zone that has just begun to work may be the site's: Search
		// Console is then a domain property, proved through it (google.go).
		go a.startGoogle(a.bg, 0)
	}
}

// dnsWorking says whether some zone's token works.
func (a *App) dnsWorking() bool {
	if a.dns == nil {
		return false
	}
	a.dns.mu.Lock()
	defer a.dns.mu.Unlock()
	for _, err := range a.dns.errs {
		if err == nil {
			return true
		}
	}
	return false
}

// adminSectionShown has the DNS section in a live app's menu from the start:
// the page is where a zone is set up. A staging copy, which keeps no DNS,
// has it only once a token works.
func (a *App) adminSectionShown(u string) bool {
	return a.dnsPath == "" || u != a.dnsPath || a.cfg.Staging == "" || a.dnsWorking()
}

// The zone is asked, never reached into: each thing the page and the leader
// do is one question to the zone's listener (Registry.Ask), with the action
// the cloudflare endpoint documents — verify, list, put, delete, check,
// fulfil — and what it says is read from the reply.

// dnsRecord is one record of a zone, as the listener's list gives it.
type dnsRecord struct {
	ID, Type, Name, Content string
	TTL                     int
	Proxied                 *bool
	Priority                *int
}

// dnsNeed is how a zone stands with a record the app needs (the listener's
// records setting), as its check gives it. State: "in place", "missing",
// "differs", "taken" or "outside"; ID is the zone's record it is, or the one
// putting it in place changes.
type dnsNeed struct {
	Type, Name, Content, Purpose string
	FQDN, State, Detail, ID      string
	Others                       []string
}

// askDNS puts one question to a zone's listener.
func (a *App) askDNS(ctx context.Context, name string, fields map[string]any) (listener.Reply, error) {
	if err := a.Reg.Unconfigured(name); err != nil {
		return nil, err
	}
	return a.Reg.Ask(ctx, name, fields)
}

// dnsVerify asks whether the zone's token reaches it: the zone's name, and
// what is wrong when it does not.
func (a *App) dnsVerify(ctx context.Context, name string) (string, error) {
	reply, err := a.askDNS(ctx, name, map[string]any{"action": "verify"})
	if err != nil {
		return "", err
	}
	zone := replyText(reply["zone"])
	if ok, _ := reply["ok"].(bool); !ok {
		why := replyText(reply["error"])
		if why == "" {
			why = "the token does not reach the zone"
		}
		return zone, errors.New(why)
	}
	return zone, nil
}

// dnsList is every record of the zone.
func (a *App) dnsList(ctx context.Context, name string) (string, []dnsRecord, error) {
	reply, err := a.askDNS(ctx, name, map[string]any{"action": "list"})
	if err != nil {
		return "", nil, err
	}
	var out []dnsRecord
	for _, m := range replyMaps(reply["records"]) {
		out = append(out, dnsRecordOf(m))
	}
	return replyText(reply["zone"]), out, nil
}

// dnsCheck is how the zone stands with each record the app needs, and the
// lines of the records setting that could not be read.
func (a *App) dnsCheck(ctx context.Context, name string) ([]dnsNeed, []string, error) {
	reply, err := a.askDNS(ctx, name, map[string]any{"action": "check"})
	if err != nil {
		return nil, nil, err
	}
	var out []dnsNeed
	for _, m := range replyMaps(reply["needed"]) {
		out = append(out, dnsNeed{Type: replyText(m["type"]), Name: replyText(m["name"]), Content: replyText(m["content"]), Purpose: replyText(m["purpose"]),
			FQDN: replyText(m["fqdn"]), State: replyText(m["state"]), Detail: replyText(m["detail"]), ID: replyText(m["record_id"]), Others: replyStrings(m["others"])})
	}
	return out, replyStrings(reply["problems"]), nil
}

func dnsRecordOf(m map[string]any) dnsRecord {
	r := dnsRecord{ID: replyText(m["id"]), Type: replyText(m["type"]), Name: replyText(m["name"]), Content: replyText(m["content"])}
	r.TTL, _ = replyInt(m["ttl"])
	if p, ok := m["proxied"].(bool); ok {
		r.Proxied = &p
	}
	if p, ok := replyInt(m["priority"]); ok {
		r.Priority = &p
	}
	return r
}

// What a reply holds, read as the page needs it: a listener replies with Go
// values (a list of maps, a list of text), and one that came through JSON
// holds the same as []any and float64.

func replyText(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	}
	return fmt.Sprint(v)
}

func replyInt(v any) (int, bool) {
	switch t := v.(type) {
	case int:
		return t, true
	case int64:
		return int(t), true
	case float64:
		return int(t), true
	}
	return 0, false
}

func replyMaps(v any) []map[string]any {
	switch t := v.(type) {
	case []map[string]any:
		return t
	case []any:
		var out []map[string]any
		for _, e := range t {
			if m, ok := e.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func replyStrings(v any) []string {
	switch t := v.(type) {
	case []string:
		return t
	case []any:
		var out []string
		for _, e := range t {
			out = append(out, replyText(e))
		}
		return out
	}
	return nil
}

// startDNS keeps the zones: at once, every dnsEvery, and when a zone's
// settings are saved (kickDNS).
func (a *App) startDNS(ctx context.Context) {
	go func() {
		for {
			wait := dnsEvery
			if !a.keepDNS(ctx) {
				wait = dnsRetry // no leader yet after a start, or Cloudflare failed: soon again
			}
			t := time.NewTimer(wait)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			case <-a.dns.kick:
				t.Stop()
			}
		}
	}()
}

// dnsRetry is how soon the zones are kept again when they could not be.
var dnsRetry = time.Minute

func (a *App) kickDNS() {
	if a.dns == nil {
		return
	}
	select {
	case a.dns.kick <- struct{}{}:
	default:
	}
}

// keepDNS checks each zone's token, and on the leader puts the records the
// app needs in place. It reports whether that was done for every zone whose
// token works (false: not the leader yet, or Cloudflare failed).
func (a *App) keepDNS(ctx context.Context) bool {
	done := true
	for _, name := range dnsListenerNames(a.Reg) {
		cctx, cancel := context.WithTimeout(ctx, time.Minute)
		zone, err := a.dnsVerify(cctx, name)
		switch {
		case err != nil:
		case !a.Reg.Leading():
			done = false // the leader does it; a node just started may not know it yet
		default:
			if msgs, ferr := a.fulfilDNS(cctx, name, "the server"); ferr != nil {
				done = false
				a.log.Warn("DNS: the records the app needs were not all put in place", "listener", name, "zone", zone, "error", ferr)
			} else if len(msgs) > 0 {
				a.log.Warn("DNS: put the records the app needs in place", "listener", name, "zone", zone, "done", msgs)
			}
		}
		cancel()
		a.dnsSet(name, err)
	}
	return done
}

// fulfilDNS puts in place each needed record not put there before, and notes
// it (by whom), so one an admin deletes afterwards is not put back.
func (a *App) fulfilDNS(ctx context.Context, name, by string) ([]string, error) {
	if strings.TrimSpace(a.Reg.Settings(name)["records"]) == "" {
		return nil, nil // the app needs nothing in the zone
	}
	needs, _, err := a.dnsCheck(ctx, name)
	if err != nil || len(needs) == 0 {
		return nil, err
	}
	added, err := a.dnsNoted(ctx, name)
	if err != nil {
		return nil, err
	}
	return a.dnsPut(ctx, name, needs, func(st dnsNeed) bool { return !added[dnsKey(st)] }, added, by)
}

// dnsPut puts in place the needed records want picks of those check found
// missing or differing, notes each one done (and each picked one found in
// place) that noted does not hold yet, and says what was done. A name that
// points elsewhere, or is outside the zone, is left: that is for an admin.
func (a *App) dnsPut(ctx context.Context, name string, needs []dnsNeed, want func(dnsNeed) bool, noted map[string]bool, by string) ([]string, error) {
	var picked, left []dnsNeed
	for _, st := range needs {
		switch {
		case st.State != "missing" && st.State != "differs":
		case want(st):
			picked = append(picked, st)
		default:
			left = append(left, st)
		}
	}
	var done []string
	failed := map[string]string{}
	switch {
	case len(picked) == 0:
	case len(left) == 0:
		// Everything the zone lacks is wanted: the listener puts it all in
		// place, as it finds the zone.
		reply, err := a.askDNS(ctx, name, map[string]any{"action": "fulfil"})
		if err != nil {
			return nil, err
		}
		done = append(append(done, replyStrings(reply["added"])...), replyStrings(reply["changed"])...)
		for _, f := range replyStrings(reply["failed"]) {
			for _, st := range picked {
				if why, ok := strings.CutPrefix(f, st.Type+" "+st.FQDN+": "); ok {
					failed[dnsKey(st)] = why
				}
			}
		}
	default:
		// Some of what the zone lacks is to stay as it is (a record an admin
		// deleted since it was put in place), and the listener's fulfil does
		// all of it or none. A missing record is added by itself.
		//
		// TODO(listeners): the cloudflare endpoint's fulfil takes no say in
		// which needed records it puts in place. A record that differs (an
		// SPF the app's sender is added to, the app's address taking the
		// place of the edge's old one) can then not be put in place alone:
		// its action fulfil needs a field naming the records wanted (only:
		// a list of "TYPE fqdn content").
		for _, st := range picked {
			if st.State != "missing" {
				failed[dnsKey(st)] = "it can't be changed by itself while other records the app needs are missing; change it at Cloudflare, or put those back first"
				continue
			}
			fields := map[string]any{"action": "put", "type": st.Type, "name": st.FQDN, "content": st.Content, "ttl": 1}
			if st.Type == "A" || st.Type == "AAAA" || st.Type == "CNAME" {
				fields["proxied"] = false
			}
			if _, err := a.askDNS(ctx, name, fields); listener.IsPermanent(err) {
				failed[dnsKey(st)] = err.Error()
			} else if err != nil {
				return done, fmt.Errorf("%s %s: %w", st.Type, st.FQDN, err)
			} else {
				done = append(done, "added "+st.Type+" "+st.FQDN)
			}
		}
	}
	var refused []string
	for _, st := range needs {
		if !want(st) || noted[dnsKey(st)] {
			continue
		}
		if why, bad := failed[dnsKey(st)]; bad {
			refused = append(refused, st.Type+" "+st.FQDN+": "+why)
			continue
		}
		if st.State != "missing" && st.State != "differs" && st.State != "in place" {
			continue // a name pointing elsewhere: for an admin to decide, on the page
		}
		if err := a.dnsNote(ctx, name, st, by); err != nil {
			return done, err
		}
		noted[dnsKey(st)] = true
	}
	for k, why := range failed {
		if noted[k] {
			refused = append(refused, k+": "+why) // put back by hand, and refused
		}
	}
	if len(refused) > 0 {
		sort.Strings(refused)
		return done, errors.New(strings.Join(refused, "; "))
	}
	return done, nil
}

func dnsKey(st dnsNeed) string {
	return st.Type + " " + st.FQDN + " " + st.Content
}

// dnsNoted are the needed records put in place for a zone before.
func (a *App) dnsNoted(ctx context.Context, name string) (map[string]bool, error) {
	recs, err := a.dnsAdded().List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", name)}, Limit: 1000})
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, r := range recs {
		out[r.String("type")+" "+r.String("name")+" "+r.String("content")] = true
	}
	return out, nil
}

func (a *App) dnsNote(ctx context.Context, name string, st dnsNeed, by string) error {
	h := a.dnsAdded()
	return h.Save(ctx, h.New(map[string]any{"listener": name, "type": st.Type, "name": st.FQDN, "content": st.Content, "added_by": by}))
}

// The page.

type dnsRow struct {
	ID, Type, Name, Content string
	TTL, Priority           string
	Proxied, ProxiedShown   bool
	Needed                  string // why the app needs it, when it does
}

type dnsNeedRow struct {
	dnsNeed
	Class   string // ok, todo, off
	Fixable bool
}

type dnsZoneView struct {
	Listener, Zone, Problem string
	// Setup is the zone's settings as they stand, asked for on the page while
	// Cloudflare does not take them (nil: it does).
	Setup *dnsSetup
	// Done is what the page just put in place, FulfilError why it could not,
	// NeedsNote how the zone stands with what the app needs, in words.
	Done         []string
	FulfilError  string
	NeedsNote    string
	Needs        []dnsNeedRow
	NeedProblems []string
	Records      []dnsRow
}

// dnsSetup is what the page asks to set a zone up: its domain and its API
// token. One the routing file gives is the file's, and shown as it is.
type dnsSetup struct {
	Zone                 string
	ZoneFixed, HasToken  bool
	TokenFixed, Reopened bool
}

func (a *App) dnsSetupOf(name string) *dnsSetup {
	routed := a.Reg.Routing.Listeners[name].Settings
	now := a.Reg.Settings(name)
	return &dnsSetup{Zone: now["zone"], ZoneFixed: routed["zone"] != "", HasToken: now["api_token"] != "",
		TokenFixed: routed["api_token"] != "" || routed["api_token_env"] != ""}
}

// setupDNS keeps the zone and API token an admin gives on the page, opens the
// zone's listener with them and asks Cloudflare whether it takes them. It is
// Service Configuration's to do, and kept where that page keeps settings.
func (a *App) setupDNS(rq *request, name string) (string, error) {
	if !a.dnsManage(rq) {
		return "", errForbidden
	}
	ctx := rq.ctx()
	st := a.dnsSetupOf(name)
	zone := strings.ToLower(strings.TrimSpace(rq.r.PostFormValue("zone")))
	zone = strings.TrimPrefix(strings.TrimPrefix(zone, "https://"), "http://")
	zone = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSuffix(zone, "/"), "www."), ".")
	token := strings.TrimSpace(rq.r.PostFormValue("api_token"))
	switch {
	case !st.ZoneFixed && (zone == "" || !strings.Contains(zone, ".") || strings.ContainsAny(zone, " /:")):
		return "", errors.New("Give the domain as Cloudflare lists it: example.com.")
	case !st.TokenFixed && token == "" && !st.HasToken:
		return "", errors.New("Paste the API token Cloudflare made for the domain.")
	}
	a.settingsMu.Lock()
	var err error
	if !st.ZoneFixed {
		err = a.storeSetting(ctx, rq.p.ID, name, "zone", zone, false)
	}
	if err == nil && !st.TokenFixed && token != "" {
		err = a.storeSetting(ctx, rq.p.ID, name, "api_token", token, true)
	}
	if err == nil {
		values, _ := storedSettings(ctx, a.Reg, a.cfg.TokenKey, a.log)
		err = a.reopen(ctx, name, values[name])
	}
	a.settingsMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("The zone's settings could not be kept: %s", a.redactFor(name, err.Error()))
	}
	a.log.Info("DNS: a zone's settings were given on the DNS page", "by", rq.p.ID, "listener", name, "zone", a.Reg.Settings(name)["zone"])
	cctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	got, err := a.dnsVerify(cctx, name)
	a.dnsSet(name, err)
	if err != nil {
		return "", fmt.Errorf("The zone and token are kept, but Cloudflare does not take them: %s", a.redactFor(name, err.Error()))
	}
	a.kickDNS()
	return "Cloudflare takes the token for " + got + ". The records the app needs are being put in place.", nil
}

// dnsManage says whether an admin may set a zone up: Service Configuration's
// authority, the settings being its.
func (a *App) dnsManage(rq *request) bool {
	return rq.p != nil && rq.p.AdminAllowed(a.sectionLevel(servicesPath))
}

type dnsEdit struct {
	Listener, ID, Type, Name, Content, Priority string
	TTL                                         int
	Proxied                                     bool
}

type dnsDelete struct {
	Listener string
	dnsRow
}

type dnsPage struct {
	Message, Error   string
	Manage           bool // may set a zone up
	Action, Services string
	Zones            []dnsZoneView
	Types            []string
	Edit             *dnsEdit
	Delete           *dnsDelete
}

// EditFor is the form of a zone: the record being edited, else a new one.
func (p *dnsPage) EditFor(name string) dnsEdit {
	if p.Edit != nil && p.Edit.Listener == name {
		return *p.Edit
	}
	return dnsEdit{Type: "A"}
}

func (a *App) dnsAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.dnsPath); !ok {
		return err
	}
	ctx := rq.ctx()
	pg := &dnsPage{Action: a.url(a.dnsPath), Services: a.url(servicesPath), Types: dnsTypes, Manage: a.dnsManage(rq)}
	if rq.r.Method == http.MethodPost {
		msg, err := a.saveDNS(rq)
		var he *httpError
		switch {
		case errors.As(err, &he):
			return err
		case err != nil:
			pg.Error = err.Error()
			if op := rq.r.PostFormValue("op"); op == "add" || op == "save" {
				// the form as sent, to put right
				e := dnsEditFromForm(rq.r)
				if op == "save" {
					e.ID = rq.r.PostFormValue("id")
				}
				pg.Edit = &e
			}
		default:
			http.Redirect(rq.w, rq.r, a.url(a.dnsPath)+"?done="+url.QueryEscape(msg), http.StatusSeeOther)
			return nil
		}
	} else if done := rq.r.URL.Query().Get("done"); done != "" {
		pg.Message = done
	}
	q := rq.r.URL.Query()
	editL, editID, _ := strings.Cut(q.Get("edit"), ":")
	delL, delID, _ := strings.Cut(q.Get("delete"), ":")
	for _, name := range dnsListenerNames(a.Reg) {
		zv := dnsZoneView{Listener: name}
		if err := a.Reg.Unconfigured(name); err != nil {
			zv.Problem = "Not set up yet: " + err.Error()
			zv.Setup = a.dnsSetupOf(name)
			pg.Zones = append(pg.Zones, zv)
			continue
		}
		zoneName, zone, err := a.dnsList(ctx, name)
		var needs []dnsNeed
		var needProblems []string
		if err == nil {
			needs, needProblems, err = a.dnsCheck(ctx, name)
		}
		a.dnsSet(name, err)
		if err != nil {
			zv.Problem = err.Error()
			zv.Setup = a.dnsSetupOf(name)
			zv.Setup.Reopened = true
			pg.Zones = append(pg.Zones, zv)
			continue
		}
		zv.Zone = zoneName
		noted, _ := a.dnsNoted(ctx, name)
		if rq.r.Method == http.MethodGet && dnsPending(needs, noted) {
			// The token works and a record the app needs was never put in
			// place: do it now, rather than show it missing until the
			// leader's next pass.
			done, ferr := a.fulfilDNS(ctx, name, "the server")
			zv.Done = done
			if ferr != nil {
				zv.FulfilError = "A record the app needs could not be put in place: " + ferr.Error()
			}
			if len(done) > 0 {
				a.log.Warn("DNS: put the records the app needs in place", "listener", name, "zone", zoneName, "done", done)
				for i, d := range done {
					zv.Done[i] = "Just " + d + " at Cloudflare."
				}
			}
			if _, z, err := a.dnsList(ctx, name); err == nil {
				zone = z
			}
			if n, _, err := a.dnsCheck(ctx, name); err == nil {
				needs = n
			}
			noted, _ = a.dnsNoted(ctx, name)
		}
		zv.NeedsNote = dnsNeedsNote(needs, noted)
		why := map[string]string{}
		for _, st := range needs {
			row := dnsNeedRow{dnsNeed: st}
			switch st.State {
			case "in place":
				row.Class = "ok"
				why[st.ID] = orWord(st.Purpose, "the app")
			case "missing", "differs":
				row.Class, row.Fixable = "todo", true
				if st.ID != "" {
					why[st.ID] = orWord(st.Purpose, "the app")
				}
				if noted[dnsKey(st)] && row.Detail == "" {
					row.Detail = "changed or deleted at Cloudflare since it was put in place; " + map[bool]string{true: "Add", false: "Update"}[st.State == "missing"] + " puts it back"
				}
			default:
				row.Class = "off"
			}
			zv.Needs = append(zv.Needs, row)
		}
		zv.NeedProblems = needProblems
		for _, r := range zone {
			row := dnsRow{ID: r.ID, Type: r.Type, Name: r.Name, Content: r.Content, TTL: "auto", Needed: why[r.ID]}
			if r.TTL > 1 {
				row.TTL = strconv.Itoa(r.TTL)
			}
			if r.Type == "A" || r.Type == "AAAA" || r.Type == "CNAME" {
				row.ProxiedShown, row.Proxied = true, r.Proxied != nil && *r.Proxied
			}
			if r.Priority != nil && (r.Type == "MX" || r.Type == "SRV" || r.Type == "URI") {
				row.Priority = strconv.Itoa(*r.Priority)
			}
			zv.Records = append(zv.Records, row)
			if name == editL && r.ID == editID && pg.Edit == nil {
				pg.Edit = &dnsEdit{Listener: name, ID: r.ID, Type: r.Type, Name: r.Name, Content: r.Content, TTL: r.TTL, Proxied: row.Proxied, Priority: row.Priority}
			}
			if name == delL && r.ID == delID {
				pg.Delete = &dnsDelete{Listener: name, dnsRow: row}
			}
		}
		pg.Zones = append(pg.Zones, zv)
	}
	a.site.Render(a.webRequest(rq), "dns", "DNS", pg)
	return nil
}

func orWord(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

func dnsEditFromForm(r *http.Request) dnsEdit {
	ttl, _ := strconv.Atoi(strings.TrimSpace(r.PostFormValue("ttl")))
	return dnsEdit{Listener: r.PostFormValue("listener"), Type: strings.ToUpper(strings.TrimSpace(r.PostFormValue("type"))),
		Name: strings.TrimSpace(r.PostFormValue("name")), Content: strings.TrimSpace(r.PostFormValue("content")),
		TTL: ttl, Proxied: r.PostFormValue("proxied") != "", Priority: strings.TrimSpace(r.PostFormValue("priority"))}
}

// saveDNS carries out the page's form at Cloudflare: add, save (an edit),
// delete, or fulfil (put a needed record in place).
func (a *App) saveDNS(rq *request) (string, error) {
	ctx := rq.ctx()
	if err := rq.r.ParseForm(); err != nil {
		return "", err
	}
	name := rq.r.PostFormValue("listener")
	known := false
	for _, n := range dnsListenerNames(a.Reg) {
		known = known || n == name
	}
	if !known {
		return "", errStatus(http.StatusBadRequest, "no such zone")
	}
	if rq.r.PostFormValue("op") == "setup" {
		return a.setupDNS(rq, name)
	}
	if err := a.Reg.Unconfigured(name); err != nil {
		return "", err
	}
	zoneName := a.Reg.Settings(name)["zone"]
	actor := rq.p.Name
	if a.auth != nil {
		if acc, err := a.auth.Load(ctx, rq.p.ID); err == nil {
			actor = acc.String(a.auth.Class.Auth.Login)
		}
	}
	op := rq.r.PostFormValue("op")
	switch op {
	case "add", "save":
		e := dnsEditFromForm(rq.r)
		if !contains(dnsTypes, e.Type) {
			return "", fmt.Errorf("%q is not a type this page adds", e.Type)
		}
		fields := map[string]any{"action": "put", "type": e.Type, "name": e.Name, "content": e.Content, "ttl": e.TTL, "proxied": e.Proxied}
		if e.Priority != "" {
			p, err := strconv.Atoi(e.Priority)
			if err != nil || p < 0 || p > 65535 {
				return "", errors.New("the priority is a number from 0 to 65535")
			}
			fields["priority"] = p
		}
		if op == "save" {
			id := rq.r.PostFormValue("id")
			if id == "" {
				return "", errors.New("which record?")
			}
			fields["record_id"] = id
		}
		reply, err := a.askDNS(ctx, name, fields)
		if err != nil {
			return "", err
		}
		got, _ := reply["record"].(map[string]any)
		rec := dnsRecordOf(got)
		a.log.Info("DNS: a record "+map[string]string{"add": "added", "save": "changed"}[op], "actor", actor, "zone", zoneName, "type", rec.Type, "name", rec.Name)
		return fmt.Sprintf("%s %s %s at Cloudflare.", rec.Type, rec.Name, map[string]string{"add": "added", "save": "saved"}[op]), nil
	case "delete":
		id := rq.r.PostFormValue("id")
		if id == "" {
			return "", errors.New("which record?")
		}
		if _, err := a.askDNS(ctx, name, map[string]any{"action": "delete", "record_id": id}); err != nil {
			return "", err
		}
		a.log.Info("DNS: a record deleted", "actor", actor, "zone", zoneName, "id", id)
		return "Deleted from Cloudflare.", nil
	case "fulfil":
		i, err := strconv.Atoi(rq.r.PostFormValue("need"))
		states, _, lerr := a.dnsCheck(ctx, name)
		if lerr != nil {
			return "", lerr
		}
		if err != nil || i < 0 || i >= len(states) {
			return "", errors.New("which record?")
		}
		st := states[i]
		added, _ := a.dnsNoted(ctx, name)
		if added == nil {
			added = map[string]bool{}
		}
		done, err := a.dnsPut(ctx, name, states, func(n dnsNeed) bool { return dnsKey(n) == dnsKey(st) }, added, actor)
		if err != nil {
			return "", err
		}
		msg := strings.Join(done, ", ")
		a.log.Info("DNS: a needed record put in place", "actor", actor, "zone", zoneName, "done", msg)
		if msg == "" {
			return "Already in place.", nil
		}
		return strings.ToUpper(msg[:1]) + msg[1:] + " at Cloudflare.", nil
	}
	return "", errStatus(http.StatusBadRequest, "unknown action")
}

// dnsPending says whether a record the app needs was never put in place
// though it could be.
func dnsPending(needs []dnsNeed, noted map[string]bool) bool {
	for _, st := range needs {
		if (st.State == "missing" || st.State == "differs") && !noted[dnsKey(st)] {
			return true
		}
	}
	return false
}

// dnsNeedsNote says in words how the zone stands with what the app needs.
func dnsNeedsNote(needs []dnsNeed, noted map[string]bool) string {
	var in, back, taken, outside int
	for _, st := range needs {
		switch st.State {
		case "in place":
			in++
		case "missing", "differs":
			back++
		case "taken":
			taken++
		case "outside":
			outside++
		}
	}
	var out []string
	switch {
	case in == len(needs):
		return "Every record the app needs is in place."
	case in > 0:
		out = append(out, fmt.Sprintf("%d of the %d records the app needs %s in place.", in, len(needs), map[bool]string{true: "is", false: "are"}[in == 1]))
	}
	if back > 0 {
		out = append(out, "A record the app needs was changed or deleted here or at Cloudflare since it was put in place, so it isn't put back by itself: its button puts it back.")
	}
	if taken > 0 {
		out = append(out, "A name the app needs points elsewhere: the app's record is not put over it. Edit or delete the record there below if the name should be the app's.")
	}
	if outside > 0 {
		out = append(out, "A record the app needs is not in this zone: it belongs in another zone.")
	}
	return strings.Join(out, " ")
}
