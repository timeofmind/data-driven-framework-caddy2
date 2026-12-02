package app

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// A new application keeps moments from its start: what it stamps is the
// instant, in UTC, and the API gives it as ISO 8601 with its Z — the same
// text whatever zone the application is in (the fixture's is Vancouver).
func TestAPIMoments(t *testing.T) {
	a, srv := newTestApp(t)
	if !a.Reg.Moments() {
		t.Fatal("a new application does not keep moments")
	}
	b := newBrowser(t, srv)
	b.signup("times@example.com", "Times")
	resp, err := b.c.Get(srv.URL + "/api/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		CSRF string `json:"csrf_token"`
	}
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	req, _ := http.NewRequest("POST", srv.URL+"/api/v1/walks", strings.NewReader(`{"day":"2026-11-02","title":"Lunch"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", me.CSRF)
	req.Header.Set("X-DD-Timezone", "Asia/Tokyo")
	resp, err = b.c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var walk map[string]any
	json.NewDecoder(resp.Body).Decode(&walk)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create: %d %v", resp.StatusCode, walk)
	}
	stamp, _ := walk["created_at"].(string)
	at, err := time.Parse("2006-01-02T15:04:05Z", stamp)
	if err != nil || time.Since(at) > time.Minute || time.Since(at) < -time.Minute {
		t.Errorf("created_at as the API gives it: %q (%v)", stamp, err)
	}
	if walk["day"] != "2026-11-02" {
		t.Errorf("a date is as written: %v", walk["day"])
	}
}
