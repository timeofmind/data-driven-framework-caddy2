package app

import (
	"errors"
	"net/http"

	"github.com/timeofmind/data-driven-framework-go/host/recordsapi"
	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// api serves /api/v1/...: the host's records' API (host.Server.ServeAPI),
// and beside it what is still the server's: uploads and the stats.
func (a *App) api(rq *request, parts []string) {
	wr := a.srv.BeginAPI(rq.w, rq.r)
	rq.r, rq.p, rq.session, rq.csrf = wr.R, wr.Viewer, wr.Session, wr.CSRF
	if err := a.srv.APIRefused(wr); err != nil {
		a.srv.APIError(wr, err)
		return
	}
	if err := a.apiRoute(rq, parts); err != nil {
		a.apiError(rq, err)
	}
}

func (a *App) apiRoute(rq *request, parts []string) error {
	m := rq.r.Method
	switch {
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
	case len(parts) > 0 && parts[0] == "_stats":
		if rq.p == nil || !rq.p.Admin {
			return errForbidden
		}
		return writeJSON(rq, http.StatusOK, a.stats())
	}
	wr := a.webRequest(rq)
	if !a.srv.ServeAPI(wr, parts) {
		return errNotFound
	}
	rq.p, rq.session = wr.Viewer, wr.Session
	return nil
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
	for name, st := range a.Reg.Listeners() {
		info := map[string]any{"caps": st.Caps}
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

func writeJSON(rq *request, status int, v any) error {
	return recordsapi.WriteJSON(rq.w, status, v)
}
