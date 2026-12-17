package app

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	webux "github.com/timeofmind/data-driven-framework-go/web-ux"
)

// A browser may send the session cookie twice (one kept from before the app was
// shown in a frame, one since): the session is the one of them that is valid,
// never simply the first. A stale cookie in front used to sign nobody in.
func TestSessionCookieSentTwice(t *testing.T) {
	_, srv := newTestApp(t)
	ann := newBrowser(t, srv)
	ann.signup("ann@example.com", "Ann")
	u, _ := url.Parse(srv.URL)
	var tok string
	for _, c := range ann.c.Jar.Cookies(u) {
		if c.Name == webux.SessionCookie {
			tok = c.Value
		}
	}
	if len(tok) != 64 {
		t.Fatalf("no session cookie after signing up: %q", tok)
	}
	open := func(cookie string) (int, string) {
		req, _ := http.NewRequest("GET", srv.URL+"/c/routes/new", nil)
		req.Header.Set("Cookie", cookie)
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
	stale := strings.Repeat("0", 64)
	if code, loc := open(webux.SessionCookie + "=" + stale); code != 303 || !strings.HasPrefix(loc, "/login") {
		t.Fatalf("a stale session alone should be sent to sign in: %d %s", code, loc)
	}
	if code, loc := open(webux.SessionCookie + "=" + stale + "; " + webux.SessionCookie + "=" + tok); strings.HasPrefix(loc, "/login") {
		t.Fatalf("a stale cookie in front of the valid one signed nobody in: %d %s", code, loc)
	}
}
