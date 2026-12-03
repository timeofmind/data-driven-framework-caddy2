package app

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

// The services report says what the page has: a service an owner activated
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
	if code, body, _ := b.post("/admin/services", url.Values{"op": {"activate"}, "type": {"elasticsearch"}, "name": {"logs"}}); code != http.StatusSeeOther {
		t.Fatalf("activate: %d %s", code, extractAlert(body))
	}
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"logs"}, "s_url": {"https://logs.example:9200"}, "s_api_key": {"k-secret-123"}, "s_index": {"walks"}}); code != http.StatusSeeOther {
		t.Fatalf("its settings: %d %s", code, extractAlert(body))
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
	logs := by["logs"]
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
