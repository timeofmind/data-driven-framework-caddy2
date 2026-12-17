package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/host"
	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// Stats and Logs. Every app's admin area has Stats → Server, the admin
// package's page of every node now and the hours each node kept. An app whose routing names a
// log store has Logs under Advanced, for the owners: its script's question is
// put to the logs listener, and a line about a record of the app's says
// where the Data Manager finds it. A node's hour is kept as a record and said
// to whoever registered for hours. Neither page's answers are a member's.
func TestStatsAndLogs(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	// the log store: it takes lines, and answers a search of them
	var mu sync.Mutex
	var lines []map[string]any
	var asked string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			var doc map[string]any
			json.Unmarshal(b, &doc)
			lines = append(lines, doc)
			io.WriteString(w, "{}")
			return
		}
		asked = string(b)
		io.WriteString(w, `{"aggregations":{"lines":{"buckets":[{"key":"f1","doc_count":340,
		  "last":{"value_as_string":"2026-12-08T10:00:00.000Z"},"first":{"value_as_string":"2026-12-07T09:00:00.000Z"},"hosts":{"buckets":[{"key":"node-a"}]},
		  "sample":{"hits":{"hits":[{"_source":{"level":"error","message":"the mail was refused","class":"Member","record_id":"7"}}]}}}]}}}`)
	}))
	defer store.Close()
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	os.WriteFile(filepath.Join(dir, "routing", "logs.yaml"), []byte(fmt.Sprintf(`
listeners:
  logs: {type: elasticsearch, role: append, url: %q, index: logs-app.ops-test, private_network: "true", admin: hidden}
emits:
  hours:
    - {to: logs}
`, store.URL)), 0o644)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	ctx := context.Background()
	owner, bea := newBrowser(t, srv), newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	// a node's hour, as the host puts it on the layer: kept by the admin
	// package as a record, and said to the log store
	hour := time.Now().UTC().Truncate(time.Hour).Add(-time.Hour)
	if err := a.Reg.Push(ctx, host.HoursRoute, map[string]any{"kind": "hour", "level": "info", "message": "a node's hour",
		"node": "node-a", "hour": hour.Format("2006-01-02 15:04:05"), "heap_max": 4096, "key": "node-a " + hour.Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := len(lines)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	if len(lines) != 1 || lines[0]["kind"] != "hour" || lines[0]["node"] != "node-a" || lines[0]["heap_max"] == nil {
		t.Errorf("the hour, as the log store was told it: %v", lines)
	}
	mu.Unlock()
	if recs, err := a.Reg.MustClass("DdNodeHour").List(ctx, runtimeQueryAll); err != nil || len(recs) != 1 || recs[0].String("node") != "node-a" || recs[0].Int("heap_max") != 4096 {
		t.Fatalf("the hours kept: %v %v", recs, err)
	}

	// Stats → Server: the admin package's page, every admin's; the menu's
	// own address leads to it
	if code, _, _ := bea.get("/admin/stats/server"); code == http.StatusOK {
		t.Fatalf("a member at the Server page: %d", code)
	}
	code, body, _ := owner.get("/admin/stats/server")
	if code != http.StatusOK || !strings.Contains(body, "The nodes now") || !strings.Contains(body, "By the hour") || !strings.Contains(body, "node-a") ||
		!strings.Contains(body, `<a href="/admin/stats/waiting">Waiting saves</a>`) || !strings.Contains(body, `<a href="/admin/logs">Logs</a></div>`) {
		t.Fatalf("the Server page: %d\n%s", code, body)
	}
	if strings.Index(body, "<summary>Stats") > strings.Index(body, "<summary>Advanced") {
		t.Errorf("Stats is after Advanced in the menu")
	}
	if code, _, hd := owner.get("/admin/stats"); code != http.StatusOK && hd.Get("Location") == "" {
		t.Errorf("the menu's own address: %d", code)
	}

	// Waiting saves: the admin package's page, at level 2
	if code, _, _ := bea.get("/admin/stats/waiting"); code == http.StatusOK {
		t.Fatalf("a member at Waiting saves: %d", code)
	}
	if code, body, _ := owner.get("/admin/stats/waiting"); code != http.StatusOK || !strings.Contains(body, "Nothing is waiting") {
		t.Fatalf("the Waiting saves page: %d\n%s", code, body)
	}

	// Logs: the admin package's page, at level 2; the log store asked for
	// its distinct lines, kept as records by their fingerprint
	a.Reg.AskDue(ctx, time.Now().Add(time.Hour))
	var line *runtime.Record
	for i := 0; i < 250 && line == nil; i++ {
		if recs, _ := a.Reg.MustClass("DdLogLine").List(ctx, runtimeQueryAll); len(recs) > 0 {
			line = recs[0]
		}
		time.Sleep(20 * time.Millisecond)
	}
	if line == nil || line.String("fingerprint") != "f1" || line.String("level") != "error" || line.String("message") != "the mail was refused" || line.Int("count") != 340 ||
		!strings.Contains(line.String("hosts"), "node-a") || !strings.Contains(line.String("sample"), "record_id") {
		t.Fatalf("the log's line, as kept: %v", line)
	}
	mu.Lock()
	if !strings.Contains(asked, `"size":100`) {
		t.Errorf("what the log store was asked: %s", asked)
	}
	mu.Unlock()
	if code, _, _ := bea.get("/admin/logs"); code == http.StatusOK {
		t.Fatalf("a member at Logs: %d", code)
	}
	code, body, _ = owner.get("/admin/logs")
	if code != http.StatusOK || !strings.Contains(body, "the mail was refused") || !strings.Contains(body, `<a href="/admin/logs" class="active">Logs</a>`) {
		t.Fatalf("the Logs page: %d\n%s", code, body)
	}
}

// An app whose routing names no log store has no Logs page.
func TestNoLogsWithoutALogStore(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	owner := newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	code, body, _ := owner.get("/admin/stats/server")
	if code != http.StatusOK || strings.Contains(body, ">Logs</a>") || !strings.Contains(body, "None has ended since") {
		t.Fatalf("the Server page: %d\n%s", code, body)
	}
	if code, _, _ := owner.get("/admin/logs"); code == http.StatusOK {
		t.Errorf("a Logs page with no log store: %d", code)
	}
}

var runtimeQueryAll = runtime.Query{}
