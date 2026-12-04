package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// A write that says the version it was made from (If-Match) is refused when
// a field it writes was changed since by someone else — whatever it was
// changed to. A client that read a walk, and sends the title another has
// already given it, is not told its write was saved: it was made from a
// record that is no longer the record. A write from a version this node
// holds no word of (it was read on a node ahead of this one, or with a save
// laid over it that was never taken) is refused too: nothing can be said of
// what changed, which is not that nothing did. A field nobody changed since
// is written.
func TestAWriteFromAnOlderVersion(t *testing.T) {
	a, err := New(context.Background(), Config{
		AppDir: fixtureApp, Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "app.db"),
		LogDir: filepath.Join(t.TempDir(), "log"), UploadDir: t.TempDir(),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	b := newBrowser(t, srv)
	b.signup("ifmatch@example.com", "Ifmatch")
	_, body, hdr := b.get("/api/v1/me")
	csrf := hdr.Get("X-CSRF-Token")
	if csrf == "" {
		t.Fatalf("no token: %s", body)
	}
	call := func(method, path, body string, from int64) (int, map[string]any) {
		t.Helper()
		h := map[string]string{}
		if from != 0 {
			h["If-Match"] = fmt.Sprintf("%q", fmt.Sprint(from))
		}
		code, raw := b.call(method, path, body, csrf, h)
		var out map[string]any
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.UseNumber()
		dec.Decode(&out)
		return code, out
	}
	version := func(out map[string]any) int64 {
		t.Helper()
		n, _ := out["_version"].(json.Number)
		v, _ := n.Int64()
		if v == 0 {
			t.Fatalf("no version in %v", out)
		}
		return v
	}
	code, made := call("POST", "/api/v1/walks", `{"day":"2026-11-02","title":"Lunch","distance_km":5}`, 0)
	if code != 201 {
		t.Fatalf("create: %d %v", code, made)
	}
	walk := "/api/v1/walks/" + fmt.Sprint(made["id"])
	read := version(made) // what two clients both read

	// The first writes a title from what it read.
	code, out := call("PATCH", walk, `{"title":"Supper"}`, read)
	if code != 200 || out["title"] != "Supper" {
		t.Fatalf("a write from the version held: %d %v", code, out)
	}
	now := version(out)
	if now == read {
		t.Fatal("the record's version did not move with the change")
	}
	// The second, from the same read, sends the very title the record now has.
	if code, out := call("PATCH", walk, `{"title":"Supper"}`, read); code != 409 {
		t.Errorf("the value another already wrote, from the version before: %d %v (want 409: it was not this write that was saved)", code, out)
	}
	// And another title: refused the same.
	if code, out := call("PATCH", walk, `{"title":"Tea"}`, read); code != 409 {
		t.Errorf("a field changed since the version read: %d %v", code, out)
	}
	// A field nobody changed since is written, from the old version.
	code, out = call("PATCH", walk, `{"distance_km":6}`, read)
	if code != 200 || out["title"] != "Supper" || fmt.Sprint(out["distance_km"]) != "6" {
		t.Errorf("a field not changed since the version read: %d %v", code, out)
	}
	now = version(out)
	// From a version this node has no word of — ahead of what it holds.
	if code, out := call("PATCH", walk, `{"title":"Supper"}`, now+1000); code != 409 {
		t.Errorf("a write from a version this node does not hold: %d %v", code, out)
	}
	// What the record is, after all of it.
	_, got := call("GET", walk, "", 0)
	if got["title"] != "Supper" || fmt.Sprint(got["distance_km"]) != "6" || version(got) != now {
		t.Errorf("the record: %v", got)
	}
	// With no version said, a write is taken as it always was.
	if code, out := call("PATCH", walk, `{"title":"Tea"}`, 0); code != 200 || out["title"] != "Tea" {
		t.Errorf("a write that says no version: %d %v", code, out)
	}
}
