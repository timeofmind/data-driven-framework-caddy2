package app

import (
	"io"
	"net/http"
)

// healthPath is where a load balancer or a deploy asks whether this node
// should be sent requests.
const healthPath = "/_dd/health"

// health answers 200 once the node is ready for requests — the app is loaded
// (it would not be answering otherwise), and, in a cluster, the node has
// joined and its log is level with its leader's — and 503 with what it is
// waiting for until then. It draws no page, reads no record and opens no
// session: asking it every few seconds costs nothing, a page that redirects
// or fails does not make a working node look down, and a node that is up but
// behind its partner is left out until it has caught up.
func (a *App) health(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if c := a.Reg.ClusterOf(); c != nil {
		if ok, why := c.Ready(); !ok {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, why+"\n")
			return
		}
	}
	io.WriteString(w, "ok\n")
}
