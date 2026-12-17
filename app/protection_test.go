package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// Bot Protection: with bot_defence, every page asks for the edge's solver
// script and the app takes the bot_protection package: its page lists where
// the app takes writes, and an admin opts a path out, kept in the app's data
// (dd_bot_exempt) where the hosting reads it. Without bot_defence, neither.
func TestBotProtection(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), BotDefence: "/siteprotect/hashcash.js",
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	owner, bea := newBrowser(t, srv), newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	tag := `<script src="/siteprotect/hashcash.js" async></script>`
	if _, body, _ := bea.get("/"); !strings.Contains(body, tag) {
		t.Fatalf("the home page has no solver:\n%s", body)
	}
	if code, _, _ := bea.get("/admin/bot-protection"); code != http.StatusForbidden {
		t.Fatalf("a member at the page: %d", code)
	}
	var body string
	for i := 0; i < 100; i++ {
		_, body, _ = owner.get("/admin/bot-protection")
		if strings.Contains(body, "/api/v1/*") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.Contains(body, ">Bot Protection</a>") || !strings.Contains(body, "/api/v1/*") {
		t.Fatalf("the page:\n%s", body)
	}
	if code, body, _ := owner.post("/admin/bot-protection", url.Values{"_view": {"protect_add"}, "path": {"/hooks/partner"}}); code != http.StatusSeeOther {
		t.Fatalf("opting out: %d\n%s", code, extractAlert(body))
	}
	r, err := a.Reg.MustClass("DdBotExempt").First(context.Background(), runtime.Query{Where: []runtime.Cond{runtime.Eq("path", "/hooks/partner")}})
	if err != nil || r.String("added_by") != "admin@example.com" {
		t.Fatalf("kept: %v %v", r, err)
	}
	if code, _, _ := owner.post("/admin/bot-protection", url.Values{"_view": {"protect_add"}, "path": {"/x {"}}); code == http.StatusSeeOther {
		t.Fatal("a path that is none was taken")
	}

	// without bot_defence: no solver, no page
	_, psrv := newServicesApp(t, servicesFixture(t, true), []byte("0123456789abcdef0123456789abcdef"))
	pb := newBrowser(t, psrv)
	pb.owner("admin@example.com", "Owner")
	if _, body, _ := pb.get("/"); strings.Contains(body, "hashcash") {
		t.Fatal("a solver without bot_defence")
	}
	if code, _, _ := pb.get("/admin/bot-protection"); code == http.StatusOK {
		t.Fatal("the page without bot_defence")
	}
}
