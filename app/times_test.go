package app

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// An application says whether its datetimes are moments (app.yaml, times:
// utc); a node asks no store to know. One that says nothing keeps wall
// clocks, as it always did. With moments what it stamps is the instant, in
// UTC, and the API gives it as ISO 8601 with its Z — the same text whatever
// zone the application is in (the fixture's is Vancouver).
func TestAPIMoments(t *testing.T) {
	if a, _ := newTestApp(t); a.Reg.Moments() {
		t.Fatal("an application that does not say its times are moments was taken to keep them")
	}
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS(fixtureApp)); err != nil {
		t.Fatal(err)
	}
	man, err := os.ReadFile(filepath.Join(dir, "app.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.yaml"), append(man, "\ntimes: utc\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	a, srv := newTestAppAt(t, dir)
	if !a.Reg.Moments() {
		t.Fatal("an application that says times: utc does not keep moments")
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

// The operator's tool: with no node running, an application's store is
// converted once; a second time is refused; and it can be put back.
func TestConvertTimes(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("run on SQLite")
	}
	ctx := context.Background()
	cfg := Config{AppDir: fixtureApp, Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "app.db"), UploadDir: t.TempDir(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	newBrowser(t, srv).signup("times@example.com", "Times") // a member, a session: records with times in them
	srv.Close()
	a.Close()
	said, err := ConvertTimes(ctx, cfg, "convert")
	if err != nil || !strings.Contains(said, "times: utc") || strings.HasPrefix(said, "converted 0 ") {
		t.Fatalf("convert: %q %v", said, err)
	}
	if _, err := ConvertTimes(ctx, cfg, "convert"); err == nil {
		t.Error("a store converted already was converted again")
	}
	if said, err := ConvertTimes(ctx, cfg, "revert"); err != nil || !strings.HasPrefix(said, "put back ") {
		t.Errorf("revert: %q %v", said, err)
	}
}
