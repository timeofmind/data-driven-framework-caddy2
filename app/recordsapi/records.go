// Package recordsapi serves a class's records as JSON to one viewer: a list,
// a record, a save, a delete.
//
// It is a package of its own so that it cannot go round the access rules.
// All it is given is the class's records as the viewer may read and change
// them (runtime.Handle.For): the rules are applied there, to every read and
// every write, and it gives out nothing that is not under them. The
// application, its registry and its handles are in a package this one does
// not import — and cannot, since that package imports this one — so nothing
// here can name them: a way past the rules does not compile. A route over
// records is written here, and is under the rules by being here; one that
// needs more than the guarded records offer has it added to them
// (runtime/guarded.go).
package recordsapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
	"github.com/timeofmind/data-driven-framework-go/value"
)

// Error is a request refused: the status to answer with, what to say, and
// the fields at fault.
type Error struct {
	Status int
	Msg    string
	Fields runtime.FieldErrors
}

func (e *Error) Error() string { return e.Msg }

func errStatus(status int, msg string) error { return &Error{Status: status, Msg: msg} }

var (
	errNotFound  = errStatus(http.StatusNotFound, "Not found")
	errForbidden = errStatus(http.StatusForbidden, "You don't have permission to do that")
)

// API answers one request for one class's records.
type API struct {
	// Records are the class's records as the viewer may read and change
	// them: the only way to them there is here.
	Records *runtime.Guarded
	Ctx     context.Context
	W       http.ResponseWriter
	R       *http.Request
	// Save is the page engine's save for a viewer (the owner filled in,
	// every link one the viewer may make), itself through the same rules.
	Save func(ctx context.Context, p *runtime.Principal, rec *runtime.Record) error
}

// Serve answers a request for the class's records (rest empty) or one of
// them (rest: its id).
func (ra *API) Serve(method string, rest []string) error {
	if len(rest) == 0 {
		switch method {
		case http.MethodGet:
			return ra.list()
		case http.MethodPost:
			if !ra.Records.MayCreate() {
				return errForbidden
			}
			return ra.write(ra.Records.New(nil), http.StatusCreated, 0, 0)
		}
		return errStatus(http.StatusMethodNotAllowed, "method not allowed")
	}
	id, err := strconv.ParseInt(rest[0], 10, 64)
	if err != nil || len(rest) > 1 {
		return errNotFound
	}
	// 404 when it doesn't exist or the viewer may not read it: a private
	// record's existence is not revealed.
	rec, err := ra.Records.Load(ra.Ctx, id)
	if err != nil {
		return err
	}
	ra.Records.LoadLinks(ra.Ctx, rec)
	switch method {
	case http.MethodGet:
		if rec.Version != 0 {
			ra.W.Header().Set("ETag", fmt.Sprintf("\"%d\"", rec.Version))
		}
		return WriteJSON(ra.W, http.StatusOK, ra.record(rec, false))
	case http.MethodPut, http.MethodPatch:
		if ok, _ := ra.Records.MayWrite(ra.Ctx, rec); !ok {
			return errForbidden
		}
		// If-Match: the version the client read; a field changed since
		// by someone else is a conflict.
		var read, held int64
		if im := strings.Trim(ra.R.Header.Get("If-Match"), "\" "); im != "" {
			if v, err := strconv.ParseInt(im, 10, 64); err == nil {
				read, held = v, rec.Version
				rec.Version = v
			}
		}
		return ra.write(rec, http.StatusOK, read, held)
	case http.MethodDelete:
		if err := ra.Records.Delete(ra.Ctx, rec.ID()); err != nil {
			if errors.Is(err, runtime.ErrDenied) {
				return errForbidden
			}
			var keep *runtime.KeepError
			if errors.As(err, &keep) {
				return errStatus(http.StatusConflict, keep.Msg)
			}
			return errStatus(http.StatusConflict, "cannot delete: other records depend on it")
		}
		ra.W.WriteHeader(http.StatusNoContent)
		return nil
	}
	return errStatus(http.StatusMethodNotAllowed, "method not allowed")
}

// query reads a list's conditions from the query string: field=value for
// enums, booleans, dates and links; q searches the title field; mine=1 the
// viewer's own; order=field [asc|desc]. They narrow what is asked for; what
// the viewer may read of it is the records' own to say.
func (ra *API) query() (runtime.Query, error) {
	c, p := ra.Records.Class(), ra.Records.Principal()
	vals := ra.R.URL.Query()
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
				for _, part := range strings.Split(vs[0], ",") {
					if v, err := runtime.Coerce(s, strings.TrimSpace(part)); err == nil && len(in) < 100 {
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
		if p == nil {
			return q, errStatus(http.StatusUnauthorized, "sign in required")
		}
		if o := OwnerOf(c); o != "" {
			q.Where = append(q.Where, runtime.Eq(o, p.ID))
		}
	}
	if ob := vals.Get("order"); ob != "" {
		if f := strings.Fields(ob); c.Slot(f[0]) != nil {
			q.OrderBy = ob
		}
	}
	return q, nil
}

// OwnerOf is the slot that says who owns a record of the class ("": none).
func OwnerOf(c *model.Class) string {
	if c.Access == nil {
		return ""
	}
	return c.Access.Owner
}

func (ra *API) list() error {
	q, err := ra.query()
	if err != nil {
		return err
	}
	if !ra.Records.ReadsAny() {
		if ra.Records.Principal() == nil {
			return errStatus(http.StatusUnauthorized, "sign in required")
		}
		return errForbidden
	}
	total, err := ra.Records.Count(ra.Ctx, q)
	if err != nil {
		return err
	}
	pageNo, _ := strconv.Atoi(ra.R.URL.Query().Get("page"))
	per, _ := strconv.Atoi(ra.R.URL.Query().Get("per_page"))
	pageNo = max(pageNo, 1)
	if per <= 0 || per > 200 {
		per = 20
	}
	q.Limit, q.Offset = per, (pageNo-1)*per
	recs, err := ra.Records.List(ra.Ctx, q)
	if err != nil {
		return err
	}
	if len(ra.Records.Class().Computed) > 0 {
		ra.Records.LoadLinks(ra.Ctx, recs...) // the counts the computed values read, grouped for the page
	}
	data := make([]map[string]any, len(recs))
	for i, r := range recs {
		data[i] = ra.record(r, true)
	}
	return WriteJSON(ra.W, http.StatusOK, map[string]any{"data": data, "total": total, "page": pageNo, "per_page": per})
}

// write saves rec from the request's body: a new record (the viewer may
// create one), or one the viewer may write. read and held: the version the
// client says it read (If-Match) and the version the record is held at; 0
// when the client said none.
func (ra *API) write(rec *runtime.Record, status int, read, held int64) error {
	c, p := ra.Records.Class(), ra.Records.Principal()
	var in map[string]any
	dec := json.NewDecoder(http.MaxBytesReader(ra.W, ra.R.Body, 1<<20))
	dec.UseNumber()
	if err := dec.Decode(&in); err != nil {
		return errStatus(http.StatusBadRequest, "body must be a JSON object")
	}
	if c.Auth != nil {
		if v, ok := in[c.Auth.Login].(string); ok {
			in[c.Auth.Login] = strings.ToLower(strings.TrimSpace(v))
		}
		// Changing an account's password takes the current one (admins excepted).
		if pw, _ := in[c.Auth.Password].(string); pw != "" && rec.Persisted() && !p.Admin {
			cur, _ := in["current_password"].(string)
			if !runtime.CheckPassword(rec, c.Auth.Password, cur) {
				return &Error{Status: http.StatusUnprocessableEntity, Msg: "validation failed",
					Fields: runtime.FieldErrors{"current_password": "doesn't match your current password"}}
			}
		}
	}
	role := ra.Records.WriterRole(ra.Ctx, rec)
	// A party creating the record names its owner (access: party_creates);
	// Assign then takes only the owner, the party and write: party fields.
	if !ra.Records.PartyCreating(ra.Ctx, rec, in) {
		for k := range in {
			if s := c.Slot(k); s == nil || s.APIReadOnly || !runtime.SlotSettable(rec, s, role) || k == OwnerOf(c) {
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
	if read != 0 && read != held {
		if changed, known, tracked := ra.Records.ChangedBetween(rec.ID(), read, held); tracked {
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
				return &Error{Status: http.StatusConflict, Msg: "the record was changed by someone else", Fields: fields}
			}
		}
	}
	if errs := ra.Records.Assign(ra.Ctx, rec, in, OwnerOf(c)); errs != nil {
		return &Error{Status: http.StatusUnprocessableEntity, Msg: "validation failed", Fields: errs}
	}
	if err := ra.Save(ra.Ctx, p, rec); err != nil {
		if errors.Is(err, ux.ErrForbidden) {
			return errForbidden
		}
		var conflict *runtime.Conflict
		if errors.As(err, &conflict) {
			fields := runtime.FieldErrors{}
			for _, f := range conflict.Fields {
				fields[f] = "changed by someone else since the version you read"
			}
			return &Error{Status: http.StatusConflict, Msg: "the record was changed by someone else", Fields: fields}
		}
		var fe runtime.FieldErrors
		if errors.As(err, &fe) {
			return &Error{Status: http.StatusUnprocessableEntity, Msg: ux.GeneralError(fe), Fields: fe}
		}
		return err
	}
	return WriteJSON(ra.W, status, ra.record(rec, false))
}

// record is a record as the API answers it: the slots the viewer may see,
// the class's computed values (those the viewer may see: none read a slot
// kept from them), worked out as a page would show them, and _version, the
// record's version, for a client to hand back as _seen. loaded: the record's
// links and counts are loaded already (a list loads them at once).
func (ra *API) record(rec *runtime.Record, loaded bool) map[string]any {
	p := ra.Records.Principal()
	out := rec.PublicFor(p)
	if len(rec.Class.Computed) > 0 {
		if !loaded {
			ra.Records.LoadLinks(ra.Ctx, rec)
		}
		for k, v := range runtime.ComputedFor(rec, p) {
			if _, slot := out[k]; !slot {
				out[k] = v
			}
		}
	}
	// A moment as an API gives it: ISO 8601, in UTC (2026-12-02T02:00:00Z).
	for _, sl := range rec.Class.AllSlots() {
		if sl.Type == "datetime" {
			if str, ok := out[sl.Name].(string); ok && str != "" {
				out[sl.Name] = value.ISO(str)
			}
		}
	}
	if rec.Version != 0 {
		out["_version"] = rec.Version
	}
	return out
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

// WriteJSON answers with v as JSON.
func WriteJSON(w http.ResponseWriter, status int, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(true)
	if err := enc.Encode(v); err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
	return nil
}
