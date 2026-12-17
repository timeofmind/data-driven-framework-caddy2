package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// The services report says what the page has: a service an owner set up
// and gave its keys waits to be hooked up, a secret's value is never in it,
// and a routed service still without its key says so.
func TestServicesReport(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	// an owner sets up a service before the app uses it, and gives it its keys
	ctx := context.Background()
	a.Reg.AskDue(ctx, time.Now().Add(time.Hour))
	var kind []*runtime.Record
	for i := 0; i < 100 && len(kind) == 0; i++ {
		kind, _ = a.Reg.MustClass("DdServiceKind").List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("type", "elasticsearch")}})
		time.Sleep(20 * time.Millisecond)
	}
	if len(kind) != 1 {
		t.Fatal("elasticsearch is not offered to set up")
	}
	if code, body, _ := b.post("/admin/services", url.Values{"_view": {"services_setup"}, "kind_id": {fmt.Sprint(kind[0].ID())}, "name": {"elasticsearch"}}); code != http.StatusSeeOther {
		t.Fatalf("set up: %d %s", code, extractAlert(body))
	}
	rows := a.Reg.MustClass("DdServiceSetting")
	for _, v := range []map[string]any{{"listener": "elasticsearch", "setting": "url", "value": "https://logs.example:9200"}, {"listener": "elasticsearch", "setting": "index", "value": "walks"},
		{"listener": "elasticsearch", "setting": "api_key", "secret": true, "secret_value": "k-secret-123"}} {
		if err := rows.Save(ctx, rows.New(v)); err != nil {
			t.Fatal(err)
		}
	}
	srv.Close()
	a.Close()

	svcs, err := Services(context.Background(), dir, "")
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]ServiceReport{}
	for _, s := range svcs {
		by[s.Name] = s
	}
	if _, ok := by["db"]; ok {
		t.Error("the app's store is not a service")
	}
	logs := by["elasticsearch"]
	if logs.Kind != "elasticsearch" || logs.Routed || !logs.Waiting || !slices.Equal(logs.Given, []string{"api_key", "index", "url"}) || len(logs.Missing) != 0 {
		t.Fatalf("the activated service: %+v", logs)
	}
	if _, shown := logs.Values["api_key"]; shown || logs.Values["url"] != "https://logs.example:9200" {
		t.Fatalf("values: a secret's left out, the rest given: %v", logs.Values)
	}
	coach := by["coach"]
	if !coach.Routed || coach.Waiting || coach.Kind != "llm" || !slices.Contains(coach.Missing, "claude_api_key") || !slices.Contains(coach.Routing, "claude_model") {
		t.Fatalf("a routed service without its key: %+v", coach)
	}
	copies := by["copies"]
	if !slices.Equal(copies.Classes, []string{"Route"}) || !strings.Contains(strings.Join(copies.Missing, ","), "access_key") {
		t.Fatalf("what flows to copies, and what it lacks: %+v", copies)
	}
}
