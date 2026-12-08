package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// Stats and Logs. Every app's admin area has Stats → Server: a page any admin
// opens, whose script asks for every node as it is now and draws the cards,
// and which carries the hours each node kept. An app whose routing names a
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
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	ctx := context.Background()
	owner, bea := newBrowser(t, srv), newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	// a node's hour: kept as a record, and said to the log store
	// hours after the present: the node's own sample at start is already in this one
	next := time.Now().UTC().Truncate(time.Hour).Add(2 * time.Hour)
	a.Reg.SampleHour(next.Add(30 * time.Minute))
	h := a.Reg.SampleHour(next.Add(time.Hour + 5*time.Second))
	if h == nil {
		t.Fatal("no hour ended")
	}
	h.Hour = time.Now().UTC().Truncate(time.Hour).Add(-time.Hour) // an hour the page still shows
	a.keepHour(ctx, h)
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
	if len(lines) != 1 || lines[0]["kind"] != "hour" || lines[0]["node"] != h.Node || lines[0]["level"] != "info" || lines[0]["heap_max"] == nil {
		t.Errorf("the hour, as the log store was told it: %v", lines)
	}
	mu.Unlock()
	if recs, err := a.nodeHours().List(ctx, runtimeQueryAll); err != nil || len(recs) != 1 || recs[0].String("node") != h.Node || recs[0].Int("heap_max") == 0 {
		t.Fatalf("the hours kept: %v %v", recs, err)
	}

	// Stats → Server: every admin's; the menu's own address leads to it
	if code, _, _ := bea.get(statsServerPath); code != http.StatusForbidden {
		t.Fatalf("a member at the Server page: %d", code)
	}
	code, body, _ := owner.get(statsServerPath)
	if code != http.StatusOK || !strings.Contains(body, "<h1>Server</h1>") || !strings.Contains(body, `data-dd-c="node-stats"`) || !strings.Contains(body, `"url":"/_dd/stats/now"`) ||
		!strings.Contains(body, `data-dd-c="node-hours"`) || !strings.Contains(body, `"heap_max":`) || !strings.Contains(body, `"node":"`+h.Node+`"`) ||
		!strings.Contains(body, `<summary>Stats</summary><div class="admin-sub-menu"><a href="/admin/stats/server" class="active">Server</a><a href="/admin/stats/waiting">Waiting saves</a><a href="/admin/stats/google">Google</a></div>`) || !strings.Contains(body, `"waiting":"/admin/stats/waiting"`) ||
		!strings.Contains(body, `<a href="/admin/logs">Logs</a></div>`) || !strings.Contains(body, "/_dd/stats.") {
		t.Fatalf("the Server page: %d\n%s", code, body)
	}
	if strings.Index(body, "<summary>Stats") > strings.Index(body, "<summary>Advanced") {
		t.Errorf("Stats is after Advanced in the menu")
	}
	if code, _, hd := owner.get(statsPath); code != http.StatusOK && hd.Get("Location") == "" {
		t.Errorf("the menu's own address: %d", code)
	}
	// now: the nodes as they are, for an admin alone
	if code, _, _ := bea.get(statsNowPath); code != http.StatusForbidden {
		t.Fatalf("a member asking for the nodes: %d", code)
	}
	code, body, _ = owner.get(statsNowPath)
	var now struct {
		Nodes []struct {
			Node     string
			Answered bool
			Figures  struct {
				Started   time.Time
				Memory    struct{ Heap, OS int64 }
				Records   int
				ByClass   map[string]int `json:"by_class"`
				LoadHits  int64          `json:"load_hits"`
				Listeners map[string]struct{ Waiting, Parked int64 }
			}
		}
	}
	if err := json.Unmarshal([]byte(body), &now); err != nil || code != http.StatusOK || len(now.Nodes) != 1 {
		t.Fatalf("the nodes now: %d %v\n%s", code, err, body)
	}
	if n := now.Nodes[0]; !n.Answered || n.Figures.Memory.Heap == 0 || n.Figures.Started.IsZero() || n.Figures.Records == 0 || n.Figures.ByClass["Member"] == 0 || len(n.Figures.Listeners) == 0 {
		t.Errorf("the node now: %+v", n)
	}

	// Waiting saves: the owners'; every node's lists, and an action on a save
	if code, _, _ := bea.get(waitingPath); code != http.StatusForbidden {
		t.Fatalf("a member at Waiting saves: %d", code)
	}
	if code, _, _ := bea.get(waitingAskPath); code != http.StatusForbidden {
		t.Fatalf("a member asking what waits: %d", code)
	}
	code, body, _ = owner.get(waitingPath)
	if code != http.StatusOK || !strings.Contains(body, "<h1>Waiting saves</h1>") || !strings.Contains(body, `data-dd-c="waiting-saves"`) || !strings.Contains(body, `"url":"/_dd/waiting"`) ||
		!strings.Contains(body, `<a href="/admin/stats/waiting" class="active">Waiting saves</a>`) {
		t.Fatalf("the Waiting saves page: %d\n%s", code, body)
	}
	code, body, _ = owner.get(waitingAskPath)
	var waiting struct {
		Nodes []struct {
			Answered bool
			Waiting  []json.RawMessage
			Parked   []json.RawMessage
		}
	}
	if err := json.Unmarshal([]byte(body), &waiting); err != nil || code != http.StatusOK || len(waiting.Nodes) != 1 || !waiting.Nodes[0].Answered {
		t.Fatalf("what waits: %d %v\n%s", code, err, body)
	}
	tok := owner.csrf(waitingPath)
	if code, body, _ := owner.post(waitingAskPath, url.Values{"_csrf": {tok}, "action": {"drop"}, "listener": {"db"}, "entry": {"nothing"}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("dropping a database's save: %d %s", code, body)
	}
	if code, body, _ := owner.post(waitingAskPath, url.Values{"_csrf": {tok}, "action": {"burn"}, "listener": {"db"}}); code != http.StatusBadRequest {
		t.Fatalf("an action there is none of: %d %s", code, body)
	}
	if code, body, _ := owner.post(waitingAskPath, url.Values{"_csrf": {tok}, "action": {"forget"}, "listener": {"mail"}, "position": {"99"}}); code != http.StatusUnprocessableEntity || !strings.Contains(body, "nothing is parked") {
		t.Fatalf("dropping a parked save there is none of: %d %s", code, body)
	}

	// Logs: the owners'; its question put to the logs listener
	if code, _, _ := bea.get(logsPath); code != http.StatusForbidden {
		t.Fatalf("a member at Logs: %d", code)
	}
	if code, _, _ := bea.get(logsAskPath); code != http.StatusForbidden {
		t.Fatalf("a member asking for the log: %d", code)
	}
	code, body, _ = owner.get(logsPath)
	if code != http.StatusOK || !strings.Contains(body, "<h1>Logs</h1>") || !strings.Contains(body, `data-dd-c="log-lines"`) || !strings.Contains(body, `"url":"/_dd/logs"`) ||
		!strings.Contains(body, `<a href="/admin/logs" class="active">Logs</a>`) {
		t.Fatalf("the Logs page: %d\n%s", code, body)
	}
	code, body, _ = owner.get(logsAskPath + "?limit=25&level=error&q=mail")
	var said struct {
		Error   string
		Entries []struct {
			Level, Message string
			Count          int
			RecordURL      string `json:"record_url"`
		}
	}
	if err := json.Unmarshal([]byte(body), &said); err != nil || code != http.StatusOK || said.Error != "" || len(said.Entries) != 1 {
		t.Fatalf("the log's lines: %d %v\n%s", code, err, body)
	}
	if e := said.Entries[0]; e.Level != "error" || e.Message != "the mail was refused" || e.Count != 340 || e.RecordURL != "/admin/data?key=id&type=Member&v.id=7#type-Member" {
		t.Errorf("the line: %+v", e)
	}
	mu.Lock()
	if !strings.Contains(asked, `"size":25`) || !strings.Contains(asked, `"level":"error"`) || !strings.Contains(asked, `"query":"mail"`) {
		t.Errorf("what the log store was asked: %s", asked)
	}
	mu.Unlock()
	// what cannot be asked is said in words, not as a failure of the page
	if _, body, _ := owner.get(logsAskPath + "?limit=7"); !strings.Contains(body, `"error":"The log could not be read: limit is 10, 25, 50 or 100`) {
		t.Errorf("a limit it does not take: %s", body)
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
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	code, body, _ := owner.get(statsServerPath)
	if code != http.StatusOK || strings.Contains(body, ">Logs</a>") || !strings.Contains(body, "None has ended since") {
		t.Fatalf("the Server page: %d\n%s", code, body)
	}
	if code, _, _ := owner.get(logsPath); code == http.StatusOK {
		t.Errorf("a Logs page with no log store: %d", code)
	}
	if code, _, _ := owner.get(logsAskPath); code == http.StatusOK {
		t.Errorf("the log answered with no log store: %d", code)
	}
}

var runtimeQueryAll = runtime.Query{}
