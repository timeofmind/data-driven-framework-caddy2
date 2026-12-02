package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/timeofmind/data-driven-framework-go/changelog"
	"github.com/timeofmind/data-driven-framework-go/listener"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/generator"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
	"github.com/timeofmind/data-driven-framework-go/value"
)

// api serves /api/v1/... — the same resources and access rules as the HTML
// pages, as JSON. Requests authenticate with the session cookie; unsafe
// methods must send the CSRF token (from GET /api/v1/me) in X-CSRF-Token.
func (a *App) api(rq *request, parts []string) {
	a.resolveSession(rq)
	a.ensureCSRF(rq)
	rq.w.Header().Set("Cache-Control", "no-store")
	// Every answer says the token unsafe requests must carry, so a client
	// learns it (or a change of it at sign-in) without a round trip to /me.
	rq.w.Header().Set("X-CSRF-Token", rq.csrf)
	if err := a.apiRoute(rq, parts); err != nil {
		a.apiError(rq, err)
	}
}

func (a *App) apiRoute(rq *request, parts []string) error {
	m := rq.r.Method
	unsafe := m != http.MethodGet && m != http.MethodHead && m != http.MethodOptions
	if unsafe && !a.checkCSRF(rq, rq.r.Header.Get("X-CSRF-Token")) {
		return errStatus(http.StatusForbidden, "missing or invalid X-CSRF-Token header")
	}
	if unsafe && rq.p != nil && rq.p.Guest && a.rateLimited(rq, "guest-write", a.man.guestWritesPerHour(), time.Hour) {
		return errStatus(http.StatusTooManyRequests, "too many changes from your network; try again later")
	}
	// A read that names the newest version the client has seen (_seen, as a
	// page's redraw does): this node waits to have applied it, so a read after
	// a write — on any node of the cluster — is never older than the write.
	// Every answer says the newest version this node has applied.
	if a.Reg.View != nil {
		if seen, _ := strconv.ParseInt(rq.r.URL.Query().Get("_seen"), 10, 64); seen > 0 && !unsafe {
			a.Reg.View.WaitApplied(rq.ctx(), seen, 1500*time.Millisecond)
		}
		rq.w.Header().Set("X-DD-Version", strconv.FormatInt(a.Reg.View.AppliedVersion(), 10))
	}
	switch {
	case len(parts) == 1 && parts[0] == "openapi.json":
		b, err := generator.OpenAPIJSON(a.Model, generator.OpenAPIOptions{Title: a.man.Name, BasePath: a.url("/api/v1")})
		if err != nil {
			return err
		}
		rq.w.Header().Set("Content-Type", "application/json")
		rq.w.Write(b)
		return nil
	case len(parts) == 1 && parts[0] == "_listeners":
		// The directory of listener types this framework supports, with the
		// settings each takes and which are secrets — for an admin settings
		// page offering the services an admin may supply a key for. Public
		// ones only; nothing here is a secret.
		return writeJSON(rq, http.StatusOK, map[string]any{"data": listener.Infos(false)})
	case len(parts) == 1 && parts[0] == "_look":
		// The look vocabulary of this framework, as data: the styles each
		// type of view takes, what an arrangement can hold. Nothing of the
		// app's is in it.
		return writeJSON(rq, http.StatusOK, map[string]any{"data": ux.Look()})
	case len(parts) == 1 && parts[0] == "me":
		out := map[string]any{"authenticated": rq.p != nil, "csrf_token": rq.csrf, "guests": a.guestsOffered()}
		if rq.p != nil {
			out["id"], out["name"], out["admin"], out["guest"] = rq.p.ID, rq.p.Name, rq.p.Admin, rq.p.Guest
		}
		return writeJSON(rq, http.StatusOK, out)
	case len(parts) == 1 && parts[0] == "upload" && a.uploads != nil:
		if m != http.MethodPost {
			return errStatus(http.StatusMethodNotAllowed, "use POST with multipart field \"files\"")
		}
		if err := a.requireLogin(rq); err != nil {
			return err
		}
		results, err := a.handleUpload(rq)
		if err != nil {
			return err
		}
		return writeJSON(rq, http.StatusOK, map[string]any{"results": results})
	case parts[0] == "_stats":
		if rq.p == nil || !rq.p.Admin {
			return errForbidden
		}
		return writeJSON(rq, http.StatusOK, a.stats())
	case parts[0] == "_parked":
		// Entries a destination gave up on: list them, replay one (after
		// mending what refused it), or drop one. Admins only.
		if rq.p == nil || !rq.p.Admin {
			return errForbidden
		}
		switch m {
		case http.MethodGet:
			return writeJSON(rq, http.StatusOK, map[string]any{"data": a.Reg.ParkedEntries()})
		case http.MethodPost, http.MethodDelete:
			var in struct {
				Listener string `json:"listener"`
				Position int64  `json:"position"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(rq.w, rq.r.Body, 1<<16)).Decode(&in); err != nil || in.Listener == "" || in.Position <= 0 {
				return errStatus(http.StatusBadRequest, "body must be {listener, position}")
			}
			if m == http.MethodDelete {
				if !a.Reg.Unpark(in.Listener, changelog.Position(in.Position)) {
					return errNotFound
				}
				rq.w.WriteHeader(http.StatusNoContent)
				return nil
			}
			if err := a.Reg.Replay(rq.ctx(), in.Listener, changelog.Position(in.Position)); err != nil {
				return errStatus(http.StatusUnprocessableEntity, "the destination refused it again: "+err.Error())
			}
			rq.w.WriteHeader(http.StatusNoContent)
			return nil
		}
		return errStatus(http.StatusMethodNotAllowed, "GET, POST or DELETE")
	case parts[0] == "_cache" && m == http.MethodDelete:
		if rq.p == nil || !rq.p.Admin {
			return errForbidden
		}
		// Every live node of the cluster drops what it holds, not only
		// this one: a change made outside the framework is seen everywhere.
		cleared, failed := a.Reg.ClearCache(rq.ctx())
		if len(failed) > 0 {
			out := map[string]string{}
			for n, err := range failed {
				out[n] = err.Error()
			}
			return writeJSON(rq, http.StatusBadGateway, map[string]any{"cleared": cleared, "failed": out})
		}
		rq.w.WriteHeader(http.StatusNoContent)
		return nil
	case len(parts) >= 1:
		h, ok := a.bySlug[parts[0]]
		if !ok {
			return errNotFound
		}
		rq.handle = h
		if len(parts) == 1 {
			switch m {
			case http.MethodGet:
				return a.apiList(rq)
			case http.MethodPost:
				return a.apiSave(rq, nil, http.StatusCreated)
			}
			return errStatus(http.StatusMethodNotAllowed, "method not allowed")
		}
		id, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || len(parts) > 2 {
			return errNotFound
		}
		rq.id = id
		rec, err := a.loadReadable(rq)
		if err != nil {
			return err
		}
		switch m {
		case http.MethodGet:
			if rec.Version != 0 {
				rq.w.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Version))
			}
			return writeJSON(rq, http.StatusOK, a.apiRecord(rq, rec, false))
		case http.MethodPut, http.MethodPatch:
			if ok, _ := a.Reg.Writable(rq.ctx(), rec, rq.p); !ok {
				return errForbidden
			}
			// If-Match: the version the client read; a field changed since
			// by someone else is a conflict.
			if im := strings.Trim(rq.r.Header.Get("If-Match"), "\" "); im != "" {
				if v, err := strconv.ParseInt(im, 10, 64); err == nil {
					rq.read, rq.held = v, rec.Version
					rec.Version = v
				}
			}
			return a.apiSave(rq, rec, http.StatusOK)
		case http.MethodDelete:
			if ok, _ := a.Reg.Deletable(rq.ctx(), rec, rq.p); !ok {
				return errForbidden
			}
			if err := h.Delete(rq.ctx(), rec.ID()); err != nil {
				var keep *runtime.KeepError
				if errors.As(err, &keep) {
					return errStatus(http.StatusConflict, keep.Msg)
				}
				return errStatus(http.StatusConflict, "cannot delete: other records depend on it")
			}
			rq.w.WriteHeader(http.StatusNoContent)
			return nil
		}
		return errStatus(http.StatusMethodNotAllowed, "method not allowed")
	}
	return errNotFound
}

// loadReadable loads the request's record, answering 404 when it doesn't
// exist or the viewer may not read it (a private record's existence is not
// revealed).
func (a *App) loadReadable(rq *request) (*runtime.Record, error) {
	rec, err := rq.handle.Load(rq.ctx(), rq.id)
	if err != nil {
		return nil, err
	}
	ok, err := a.Reg.Readable(rq.ctx(), rec, rq.p)
	if err != nil && !errors.Is(err, runtime.ErrNotFound) {
		return nil, err
	}
	if !ok {
		return nil, errNotFound
	}
	a.Reg.LoadLinks(rq.ctx(), rec)
	return rec, nil
}

// apiQuery reads a list's conditions from the query string: field=value for
// enums, booleans, dates and links; q searches the title field; mine=1 the
// viewer's own; order=field [asc|desc].
func (a *App) apiQuery(rq *request) (runtime.Query, error) {
	c := rq.handle.Class
	vals := rq.r.URL.Query()
	var q runtime.Query
	for key, vs := range vals {
		if len(vs) == 0 || vs[0] == "" {
			continue
		}
		// slot__contains=text: a string or text slot holding it (a wiki page's
		// links to another: body__contains=/wiki/rowing); slot__in=a,b,c: one
		// of the values (a slot filterable by equality). Never a slot private
		// to its owner.
		if name, ok := strings.CutSuffix(key, "__contains"); ok {
			if s := c.Slot(name); s != nil && publicSlot(s) && (s.Type == "string" || s.Type == "text") {
				pat := strings.NewReplacer("%", "", "_", "").Replace(vs[0])
				if strings.TrimSpace(pat) != "" {
					q.Where = append(q.Where, runtime.Cond{Field: name, Op: "like", Value: "%" + pat + "%"})
				}
			}
			continue
		}
		if name, ok := strings.CutSuffix(key, "__in"); ok {
			if s := c.Slot(name); s != nil && publicSlot(s) && equalityFilter(c, s) {
				var in []any
				for _, p := range strings.Split(vs[0], ",") {
					if v, err := runtime.Coerce(s, strings.TrimSpace(p)); err == nil && len(in) < 100 {
						in = append(in, v)
					}
				}
				if len(in) > 0 {
					q.Where = append(q.Where, runtime.Cond{Field: name, Op: "in", Value: in})
				}
			}
			continue
		}
		s := c.Slot(key)
		if s == nil || !equalityFilter(c, s) || (s.Type == "string" && !publicSlot(s)) {
			continue
		}
		v, err := runtime.Coerce(s, vs[0])
		if err != nil {
			continue
		}
		q.Where = append(q.Where, runtime.Cond{Field: key, Op: "=", Value: v})
	}
	if search := strings.TrimSpace(vals.Get("q")); search != "" {
		if ds := c.DisplaySlot(); ds != nil && (ds.Type == "string" || ds.Type == "text") {
			q.Where = append(q.Where, runtime.Cond{Field: ds.Name, Op: "like", Value: "%" + search + "%"})
		}
	}
	if vals.Get("mine") == "1" {
		if rq.p == nil {
			return q, errStatus(http.StatusUnauthorized, "sign in required")
		}
		if o := ownerOf(c); o != "" {
			q.Where = append(q.Where, runtime.Eq(o, rq.p.ID))
		}
	}
	if ob := vals.Get("order"); ob != "" {
		if f := strings.Fields(ob); c.Slot(f[0]) != nil {
			q.OrderBy = ob
		}
	}
	return q, nil
}

func ownerOf(c *model.Class) string {
	if c.Access == nil {
		return ""
	}
	return c.Access.Owner
}

func (a *App) apiList(rq *request) error {
	q, err := a.apiQuery(rq)
	if err != nil {
		return err
	}
	q, ok := rq.handle.Scope(q, rq.p)
	if !ok {
		if rq.p == nil {
			return errStatus(http.StatusUnauthorized, "sign in required")
		}
		return errForbidden
	}
	total, err := rq.handle.Count(rq.ctx(), q)
	if err != nil {
		return err
	}
	pageNo, _ := strconv.Atoi(rq.r.URL.Query().Get("page"))
	per, _ := strconv.Atoi(rq.r.URL.Query().Get("per_page"))
	pageNo = max(pageNo, 1)
	if per <= 0 || per > 200 {
		per = 20
	}
	q.Limit, q.Offset = per, (pageNo-1)*per
	recs, err := rq.handle.List(rq.ctx(), q)
	if err != nil {
		return err
	}
	if len(rq.handle.Class.Computed) > 0 {
		a.Reg.LoadLinksAll(rq.ctx(), recs) // the counts the computed values read, grouped for the page
	}
	data := make([]map[string]any, len(recs))
	for i, r := range recs {
		data[i] = a.apiRecord(rq, r, true)
	}
	return writeJSON(rq, http.StatusOK, map[string]any{"data": data, "total": total, "page": pageNo, "per_page": per})
}

func (a *App) apiSave(rq *request, rec *runtime.Record, status int) error {
	c := rq.handle.Class
	if rec == nil && rq.p == nil && a.guestsOffered() && runtime.GuestsMay(c) {
		if _, err := a.newGuest(rq); err != nil { // a visitor's first cart makes them a guest
			return err
		}
	}
	if err := a.requireLogin(rq); err != nil {
		return err
	}
	if rec == nil {
		if !runtime.CanCreate(c, rq.p) {
			return errForbidden
		}
		rec = rq.handle.New(nil)
	}
	var in map[string]any
	dec := json.NewDecoder(http.MaxBytesReader(rq.w, rq.r.Body, 1<<20))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return errStatus(http.StatusBadRequest, "body must be a JSON object")
	}
	if c.Auth != nil {
		if v, ok := in[c.Auth.Login].(string); ok {
			in[c.Auth.Login] = strings.ToLower(strings.TrimSpace(v))
		}
		// Changing an account's password takes the current one (admins excepted).
		if pw, _ := in[c.Auth.Password].(string); pw != "" && rec.Persisted() && !rq.p.Admin {
			cur, _ := in["current_password"].(string)
			if !runtime.CheckPassword(rec, c.Auth.Password, cur) {
				return &httpError{status: http.StatusUnprocessableEntity, msg: "validation failed",
					fields: runtime.FieldErrors{"current_password": "doesn't match your current password"}}
			}
		}
	}
	role := a.Reg.WriterRole(rq.ctx(), rec, rq.p)
	// A party creating the record names its owner (access: party_creates);
	// AssignFor then takes only the owner, the party and write: party fields.
	if !a.Reg.PartyCreating(rq.ctx(), rec, rq.p, in) {
		for k := range in {
			if s := c.Slot(k); s == nil || s.APIReadOnly || !runtime.SlotSettable(rec, s, role) || k == ownerOf(c) {
				delete(in, k) // read-only (and api_read_only), admin- or party-only (for others), unknown and owner fields are ignored, as in forms
			}
		}
	}
	// A value written from a version of the record that is not the one
	// held, to a slot changed since: someone else has changed it, whatever
	// they changed it to. (A value that happens to be the one the slot has
	// now is no change to save, and would be answered as saved — a client
	// that read 4, added one and sent 5 would be told so though another had
	// already made it 5.)
	if rq.read != 0 && rq.read != rq.held && a.Reg.View != nil {
		changed, known := a.Reg.View.Changed(c.Name, rec.ID(), rq.read)
		fields := runtime.FieldErrors{}
		for k := range in {
			if c.Slot(k) == nil {
				continue
			}
			if !known || containsString(changed, k) {
				fields[k] = "changed by someone else since the version you read"
			}
		}
		if len(fields) > 0 {
			return &httpError{status: http.StatusConflict, msg: "the record was changed by someone else", fields: fields}
		}
	}
	if errs := a.Reg.AssignFor(rq.ctx(), rec, rq.p, in, ownerOf(c)); errs != nil {
		return &httpError{status: http.StatusUnprocessableEntity, msg: "validation failed", fields: errs}
	}
	if err := a.engine.Save(rq.ctx(), rq.p, rec); err != nil {
		if errors.Is(err, ux.ErrForbidden) {
			return errForbidden
		}
		var conflict *runtime.Conflict
		if errors.As(err, &conflict) {
			fields := runtime.FieldErrors{}
			for _, f := range conflict.Fields {
				fields[f] = "changed by someone else since the version you read"
			}
			return &httpError{status: http.StatusConflict, msg: "the record was changed by someone else", fields: fields}
		}
		var fe runtime.FieldErrors
		if errors.As(err, &fe) {
			return &httpError{status: http.StatusUnprocessableEntity, msg: ux.GeneralError(fe), fields: fe}
		}
		return err
	}
	return writeJSON(rq, status, a.apiRecord(rq, rec, false))
}

// stats is what the server knows about itself: the data view layer's
// counters and each listener.
func (a *App) stats() map[string]any {
	out := map[string]any{}
	if a.Reg.View != nil {
		out["view"] = a.Reg.View.Stats()
	}
	out["parked"] = len(a.Reg.ParkedEntries())
	ls := map[string]any{}
	for name, l := range a.Reg.Listeners {
		info := map[string]any{"caps": l.Caps()}
		if a.Reg.Log != nil {
			info["pending"] = a.Reg.Log.Pending(name)
		}
		ls[name] = info
	}
	out["listeners"] = ls
	if a.Reg.Log != nil {
		out["log"] = map[string]any{"bytes": a.Reg.Log.Size(), "last": a.Reg.Log.Last()}
	}
	if c := a.Reg.ClusterOf(); c != nil {
		out["cluster"] = c.Stats()
	}
	return out
}

func (a *App) apiError(rq *request, err error) {
	var he *httpError
	if !errors.As(err, &he) {
		if errors.Is(err, runtime.ErrNotFound) {
			he = errNotFound.(*httpError)
		} else {
			a.log.Error("api request failed", "path", rq.r.URL.Path, "error", err)
			he = &httpError{status: http.StatusInternalServerError, msg: "internal error"}
		}
	}
	// The failure in its one form (runtime.ErrorJSON), and nothing beside
	// it: what a script reads, and what the framework reports and logs.
	body := runtime.ErrorJSON(runtime.FailureForStatus(he.status, he.msg, he.fields))
	writeJSON(rq, he.status, body)
}

// apiRecord is a record as the API gives it: the slots the viewer may see,
// and _version, the record's version, for a client to hand back as _seen.
// apiRecord is a record as the API answers it: the slots the viewer may see,
// and the class's computed values (those the viewer may see: none read a slot
// kept from them), worked out as a page would show them. loaded: the
// record's links and counts are loaded already (a list loads them at once).
func (a *App) apiRecord(rq *request, rec *runtime.Record, loaded bool) map[string]any {
	out := rec.PublicFor(rq.p)
	if len(rec.Class.Computed) > 0 {
		if !loaded {
			a.Reg.LoadLinks(rq.ctx(), rec)
		}
		for k, v := range runtime.ComputedFor(rec, rq.p) {
			if _, slot := out[k]; !slot {
				out[k] = v
			}
		}
	}
	// A moment as an API gives it: ISO 8601, in UTC (2026-12-02T02:00:00Z).
	if a.Reg.Moments() {
		for _, sl := range rec.Class.AllSlots() {
			if sl.Type == "datetime" && sl.Moment {
				if str, ok := out[sl.Name].(string); ok && str != "" {
					out[sl.Name] = value.ISO(str)
				}
			}
		}
	}
	if rec.Version != 0 {
		out["_version"] = rec.Version
	}
	return out
}

func writeJSON(rq *request, status int, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(true)
	if err := enc.Encode(v); err != nil {
		return err
	}
	rq.w.Header().Set("Content-Type", "application/json; charset=utf-8")
	rq.w.WriteHeader(status)
	rq.w.Write(buf.Bytes())
	return nil
}

// equalityFilter: the API filters a class's records by s's value — a link,
// an enum, a boolean, a date, or a string unique on its own (a slug).
func equalityFilter(c *model.Class, s *model.Slot) bool {
	if c.BelongsToVia(s.Name) != nil || s.Type == "enum" || s.Type == "boolean" || s.Type == "date" {
		return true
	}
	if s.Type == "string" {
		for _, k := range c.UniqueConstraints() {
			if len(k.Columns) == 1 && k.Columns[0] == s.Name {
				return true
			}
		}
	}
	return false
}

// publicSlot: s's value is anyone's to read (not owner-only, not hidden
// while private_when holds, not a password), so filtering by it reveals
// nothing.
func publicSlot(s *model.Slot) bool {
	return s.Type != "password" && s.Read != "owner" && s.PrivateWhen == nil
}

func containsString(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
