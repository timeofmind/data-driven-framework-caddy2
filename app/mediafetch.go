package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-listeners/endpoint"
	"github.com/timeofmind/data-driven-framework-listeners/media"
)

// A picture brought into the media library from an address (the Media page's
// "Add from a web address"). The server never fetches for itself: every app
// has an imagefetch listener — the routing's own when it declares one, else
// one the handler adds (imageFetchRoute) — and the page's call asks it. That
// listener takes only a public https address, follows no redirect, and
// replies with the bytes only when they are a JPEG, PNG, GIF or WebP that
// decodes, up to 10 MB; what it gives is then put in the library as an
// uploaded file is.

// imageFetchName is the name of the listener the handler adds.
const imageFetchName = "dd_imagefetch"

// imageFetchRoute gives the routing an imagefetch listener unless it has one
// of its own: the listener of every app's Media page.
func imageFetchRoute(rt *routing.Routing) {
	if rt == nil || imageFetcher(rt) != "" {
		return
	}
	if rt.Listeners == nil {
		rt.Listeners = map[string]listener.Config{}
	}
	rt.Listeners[imageFetchName] = listener.Config{Name: imageFetchName, Type: "imagefetch", Settings: map[string]string{}}
}

// imageFetcher names the routing's imagefetch listener: the first by name,
// "" when it has none.
func imageFetcher(rt *routing.Routing) string {
	name := ""
	for n, cfg := range rt.Listeners {
		if cfg.Type == "imagefetch" && (name == "" || n < name) {
			name = n
		}
	}
	return name
}

// mediaFetch serves POST /_dd/media/fetch {url, alt}: the picture at the
// address, fetched by the app's imagefetch listener, is put in the library,
// and the answer is its record there, as a completed upload's is.
func (a *App) mediaFetch(rq *request, c *media.Client) error {
	var req struct {
		URL string `json:"url"`
		Alt string `json:"alt"`
	}
	if err := json.NewDecoder(io.LimitReader(rq.r.Body, 64<<10)).Decode(&req); err != nil {
		return errStatus(http.StatusBadRequest, "the body is not the JSON of a fetch request")
	}
	req.URL = strings.TrimSpace(req.URL)
	if req.URL == "" {
		return errStatus(http.StatusBadRequest, "give the picture's address")
	}
	name := ""
	if a.Reg.Routing != nil {
		name = imageFetcher(a.Reg.Routing)
	}
	if name == "" || !a.outletOpen(name) {
		return errStatus(http.StatusServiceUnavailable, "this app cannot fetch pictures from an address (it has no imagefetch listener)")
	}
	ctx, cancel := context.WithTimeout(rq.ctx(), 2*time.Minute)
	defer cancel()
	reply, err := a.Reg.Ask(ctx, name, map[string]any{"url": req.URL})
	if err != nil {
		var f *endpoint.Failure
		if errors.As(err, &f) {
			status := http.StatusBadGateway
			if f.Cause == endpoint.Invalid || f.Cause == endpoint.Refused {
				status = http.StatusUnprocessableEntity
			}
			return errStatus(status, f.Message)
		}
		return errStatus(http.StatusUnprocessableEntity, err.Error())
	}
	img, _ := reply["image"].([]byte)
	ctype, _ := reply["content_type"].(string)
	if len(img) == 0 || ctype == "" {
		return errStatus(http.StatusUnprocessableEntity, "there is no picture at that address")
	}
	format, _ := reply["format"].(string)

	// the library's own three steps, as the page makes them for a file: a
	// slot, the file to the slot, the completion
	slotReq, _ := json.Marshal(map[string]any{"filename": fetchedName(req.URL, format), "content_type": ctype, "size": len(img),
		"alt": req.Alt, "login": rq.p.Name})
	status, rb, err := c.Do(ctx, http.MethodPost, "/v1/uploads", slotReq)
	if err != nil {
		return errStatus(http.StatusBadGateway, "the media library did not answer: "+err.Error())
	}
	if status < 200 || status > 299 {
		rq.w.Header().Set("Content-Type", "application/json")
		rq.w.WriteHeader(status)
		rq.w.Write(rb)
		return nil
	}
	var slot struct {
		MediaID string     `json:"media_id"`
		Upload  uploadSlot `json:"upload"`
	}
	if err := json.Unmarshal(rb, &slot); err != nil || slot.MediaID == "" || slot.Upload.URL == "" {
		return errStatus(http.StatusBadGateway, "the media library's slot is not as expected")
	}
	if ct := slot.Upload.Fields["Content-Type"]; ct != "" {
		ctype = ct // what the slot was signed for
	}
	if err := c.UploadStream(ctx, slot.Upload.URL, slot.Upload.Fields, fetchedName(req.URL, format), ctype, int64(len(img)), bytes.NewReader(img)); err != nil {
		var ae *media.APIError
		if errors.As(err, &ae) {
			return errStatus(http.StatusBadGateway, fmt.Sprintf("the bucket refused the picture (HTTP %d): %s", ae.Status, ae.Message))
		}
		return errStatus(http.StatusBadGateway, "the picture did not reach the bucket: "+err.Error())
	}
	return a.relay(rq, c, http.MethodPost, "/v1/media/"+slot.MediaID+"/complete", nil)
}

// fetchedName is the file name a fetched picture is kept under: the last part
// of its address's path, with the extension of what it turned out to be.
func fetchedName(addr, format string) string {
	base := "picture"
	if u, err := url.Parse(addr); err == nil {
		if b := path.Base(u.Path); b != "" && b != "/" && b != "." {
			base = b
		}
	}
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	var b strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	base = strings.Trim(b.String(), "-")
	if base == "" {
		base = "picture"
	}
	if len(base) > 80 {
		base = base[:80]
	}
	ext := map[string]string{"jpeg": "jpg", "png": "png", "gif": "gif", "webp": "webp"}[format]
	if ext == "" {
		ext = "img"
	}
	return base + "." + ext
}
