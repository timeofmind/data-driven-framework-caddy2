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

// The Data Manager: in every app's admin area, under Advanced, for the
// owners — the admin package's pages. It lists the app's record types (not
// the admin package's own), a type's records, a record whole (never its
// password), and saves what an owner changes in it, as any save is checked.
func TestDataManager(t *testing.T) {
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
	ctx := context.Background()
	a.Reg.AskDue(ctx, time.Now().Add(time.Hour))
	owner, bea := newBrowser(t, srv), newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	if code, _, _ := bea.get("/admin/data"); code == http.StatusOK {
		t.Fatalf("a member at the page: %d", code)
	}
	var code int
	var body string
	for i := 0; i < 250; i++ {
		if code, body, _ = owner.get("/admin/data"); strings.Contains(body, `href="/admin/data/Route"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code != http.StatusOK || !strings.Contains(body, `href="/admin/data/Member"`) || !strings.Contains(body, `href="/admin/data/Route"`) ||
		!strings.Contains(body, `<a href="/admin/data" class="active">Data Manager</a>`) {
		t.Fatalf("the page: %d\n%s", code, body)
	}
	if strings.Contains(body, "DdService") || strings.Contains(body, "dd_sessions") {
		t.Fatalf("the framework's own classes are listed:\n%s", body)
	}
	member, err := authOf(t, a).First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("email", "bea@example.com")}})
	if err != nil {
		t.Fatal(err)
	}
	at := "/admin/data/Member/" + member.String("id")
	if _, body, _ := owner.get("/admin/data/Member"); !strings.Contains(body, `href="`+at+`"`) || !strings.Contains(body, "bea@example.com") {
		t.Fatalf("the members:\n%s", body)
	}
	if code, body, _ := owner.get(at); code != http.StatusOK || !strings.Contains(body, "Bea") || strings.Contains(body, "$2") || !strings.Contains(body, at+"/edit") {
		t.Fatalf("a member whole: %d\n%s", code, body)
	}

	// a change saved; a member may not save one
	if code, _, _ := bea.post(at+"/edit", url.Values{"_view": {"data_edit"}, "name": {"Mallory"}}); code == http.StatusSeeOther {
		t.Fatal("a member's save went through")
	}
	if code, body, _ := owner.post(at+"/edit", url.Values{"_view": {"data_edit"}, "email": {"bea@example.com"}, "name": {"Beatrice"}}); code != http.StatusSeeOther {
		t.Fatalf("the save: %d\n%s", code, extractAlert(body))
	}
	if now, _ := authOf(t, a).Load(ctx, member.ID()); now.String("name") != "Beatrice" || !runtime.CheckPassword(now, "pw", "long enough pw") {
		t.Fatalf("after the save: %v", now.Values)
	}
	// a save the model refuses
	if _, body, _ := owner.post(at+"/edit", url.Values{"_view": {"data_edit"}, "email": {"admin@example.com"}, "name": {"Beatrice"}}); !strings.Contains(body, "already taken") {
		t.Fatalf("a taken value:\n%s", extractAlert(body))
	}
}

// Every app has its diagrams in the admin area, for admins alone: the admin
// package's pages, each drawn in the frame of its own the page may hold; the
// framework's own classes are not in them.
func TestDiagramsInTheAdminArea(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.MkdirAll(filepath.Join(dir, "spec"), 0o755)
	os.WriteFile(filepath.Join(dir, "spec", "business-logic.md"), []byte("# The club\n\nIt keeps its **members**.\n"), 0o644)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	a.Reg.AskDue(context.Background(), time.Now().Add(time.Hour))
	if code, _, _ := newBrowser(t, srv).get("/admin/diagrams"); code == http.StatusOK {
		t.Fatalf("a visitor reads the diagrams: %d", code)
	}
	owner := newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	var body string
	for i := 0; i < 250; i++ {
		if _, body, _ = owner.get("/admin/diagrams"); strings.Contains(body, `href="/admin/diagrams/class"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(body, `href="/admin/diagrams/class"`) || !strings.Contains(body, "Class diagram") {
		t.Fatalf("the diagrams:\n%s", body)
	}
	code, body, hdr := owner.get("/admin/diagrams" + "/class")
	if code != http.StatusOK || !strings.Contains(body, `data-dd-c="diagram"`) || !strings.Contains(body, "classDiagram") ||
		strings.Contains(body, "FrameworkFeed") || strings.Contains(body, "DdSession") || strings.Contains(body, "DdService") ||
		!strings.Contains(hdr.Get("Content-Security-Policy"), "frame-src 'self'") {
		t.Fatalf("the class diagram: %d %s\n%s", code, hdr.Get("Content-Security-Policy"), body)
	}
	code, _, hdr = owner.get("/_dd/diagram.html")
	if code != http.StatusOK || !strings.Contains(hdr.Get("Content-Security-Policy"), "frame-ancestors 'self'") || hdr.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("the frame: %d %v", code, hdr)
	}
	// the Specification: the app's documents, read only, drawn from their Markdown
	for i := 0; i < 250; i++ {
		if _, body, _ = owner.get("/admin/specification"); strings.Contains(body, `href="/admin/specification/business-logic"`) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !strings.Contains(body, "The club") {
		t.Fatalf("the Specification:\n%s", body)
	}
	if code, body, _ := owner.get("/admin/specification" + "/business-logic"); code != http.StatusOK || !strings.Contains(body, "<strong>members</strong>") || strings.Contains(body, "<textarea") {
		t.Fatalf("the specification: %d\n%s", code, body)
	}
}
