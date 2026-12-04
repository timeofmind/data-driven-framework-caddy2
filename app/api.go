package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"github.com/timeofmind/data-driven-framework-go/changelog"
	"github.com/timeofmind/data-driven-framework-go/listener"
	"net/http"
	"strconv"
	"time"

	"github.com/timeofmind/data-driven-framework-go/generator"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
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
		if len(parts) == 1 && m == http.MethodPost {
			if rq.p == nil && a.guestsOffered() && runtime.GuestsMay(h.Class) {
				if _, err := a.newGuest(rq); err != nil { // a visitor's first cart makes them a guest
					return err
				}
			}
			if err := a.requireLogin(rq); err != nil {
				return err
			}
		}
		// From here the class's records are reached as the viewer may read
		// and change them, and no other way: the records' API is handed
		// that, and neither the registry nor the handle (api_records.go).
		ra := &recordAPI{recs: h.For(rq.p), ctx: rq.ctx(), w: rq.w, r: rq.r, save: a.engine.Save}
		return ra.serve(m, parts[1:])
	}
	return errNotFound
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

func writeJSON(rq *request, status int, v any) error { return writeJSONTo(rq.w, status, v) }

func writeJSONTo(w http.ResponseWriter, status int, v any) error {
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
