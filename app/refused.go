package app

import (
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// refusedCookie carries, to the browser, what the app could not store of
// the changes it made: the database refused them for good after the save
// was answered (the framework's runtime/refused.go). components.js shows
// each once, as a red banner across the top of the window, and clears it.
const refusedCookie = "dd_refused"

// byBrowser has the changes a request saves made by its browser — known by
// the hash of its CSRF token, which every visitor has, signed in or not — and
// gives the browser, with this answer, what it is to be told of its earlier
// changes that could not be stored.
func (a *App) byBrowser(rq *request) {
	if rq.csrf == "" || a.Reg == nil {
		return
	}
	by := tokenHash(rq.csrf)
	rq.r = rq.r.WithContext(runtime.WithBy(rq.r.Context(), by))
	told := a.Reg.TakeRefusals(by)
	if len(told) == 0 {
		return
	}
	// What an earlier answer gave and the page has not shown yet is kept.
	type said struct {
		Path string            `json:"path"`
		Said []runtime.Refusal `json:"said"`
	}
	v := said{Path: a.cookiePath()}
	if c, err := rq.r.Cookie(refusedCookie); err == nil {
		if raw, err := url.QueryUnescape(c.Value); err == nil {
			json.Unmarshal([]byte(raw), &v)
		}
	}
	v.Path = a.cookiePath()
	v.Said = append(v.Said, told...)
	if len(v.Said) > 5 {
		v.Said = v.Said[len(v.Said)-5:]
	}
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	http.SetCookie(rq.w, a.cookie(&http.Cookie{Name: refusedCookie, Value: url.QueryEscape(string(b)), Path: a.cookiePath(),
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: 86400}))
}
