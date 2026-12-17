package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/timeofmind/data-driven-framework-go/host"
)

// The node's health is asked at /_dd/health: 200 and "ok" for a loaded app,
// with no session, no cookie and no page drawn; only GET and HEAD.
func TestHealth(t *testing.T) {
	a, srv := newServicesApp(t, servicesFixture(t, true), []byte("0123456789abcdef0123456789abcdef"))
	_ = a
	resp, err := http.Get(srv.URL + host.HealthPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") || resp.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("health: %d %v", resp.StatusCode, resp.Header)
	}
	if len(resp.Cookies()) != 0 {
		t.Errorf("health set cookies: %v", resp.Cookies())
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest("POST", host.HealthPath, nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("a POST: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest("GET", host.HealthPath, nil))
	if rec.Body.String() != "ok\n" {
		t.Errorf("body %q", rec.Body.String())
	}
}
