package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// The Data Manager: in every app's admin area, under Advanced, for the
// owners. It lists the app's record types (not the framework's own), finds a
// record by a unique value — or says "Nothing found" — and saves what an
// owner changes in it. admin.yaml gives it another level by its path.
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
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	ctx := context.Background()
	owner, bea := newBrowser(t, srv), newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	if code, _, _ := bea.get(dataPath); code != http.StatusForbidden {
		t.Fatalf("a member at the page: %d", code)
	}
	code, body, _ := owner.get(dataPath)
	if code != http.StatusOK || !strings.Contains(body, "<h1>Data Manager</h1>") || !strings.Contains(body, `id="type-Member"`) || !strings.Contains(body, `id="type-Route"`) ||
		!strings.Contains(body, `<summary>Advanced</summary><div class="admin-sub-menu"><a href="/admin/services">Service Configuration</a><a href="/admin/specification">Specification</a><a href="/admin/data" class="active">Data Manager</a></div>`) ||
		!strings.Contains(body, `title="Find a Member by email">email</button>`) {
		t.Fatalf("the page: %d\n%s", code, body)
	}
	if strings.Contains(body, "Framework") || strings.Contains(body, "dd_sessions") {
		t.Fatalf("the framework's own classes are listed:\n%s", body)
	}
	// the menu is on the other admin pages, Advanced after everything else,
	// Service Configuration in it and no longer beside it
	if _, body, _ := owner.get(servicesPath); !strings.Contains(body, `<summary>Advanced</summary><div class="admin-sub-menu"><a href="/admin/services" class="active">Service Configuration</a><a href="/admin/specification">Specification</a><a href="/admin/data">Data Manager</a></div>`) ||
		strings.Index(body, ">Admins</a>") > strings.Index(body, "<summary>Advanced") || strings.Contains(body, ">Services</a>") {
		t.Fatalf("the menu on Service Configuration:\n%s", body)
	}

	// found by its unique value, in whatever case of letters; nothing found
	find := func(email string) string {
		_, body, _ := owner.get(dataPath + "?" + url.Values{"type": {"Member"}, "key": {"email"}, "v.email": {email}}.Encode())
		return body
	}
	member, err := a.auth.First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("email", "bea@example.com")}})
	if err != nil {
		t.Fatal(err)
	}
	if body := find("bea@example.com"); !strings.Contains(body, `name="_id" value="`+member.String("id")+`"`) || !strings.Contains(body, `name="name" value="Bea"`) || strings.Contains(body, "$2") {
		t.Fatalf("found:\n%s", body)
	}
	if body := find("nobody@example.com"); !strings.Contains(body, "<strong>Nothing found</strong>") || strings.Contains(body, `name="_id"`) {
		t.Fatalf("not found:\n%s", body)
	}

	// a change saved; a member may not save one
	form := url.Values{"_type": {"Member"}, "_id": {member.String("id")}, "email": {"bea@example.com"}, "name": {"Beatrice"}, "tz": {member.String("tz")}}
	if code, _, _ := bea.post(dataPath, url.Values{"_csrf": {bea.csrf("/")}, "_type": form["_type"], "_id": form["_id"], "name": {"Mallory"}}); code != http.StatusForbidden {
		t.Fatalf("a member's save: %d", code)
	}
	code, body, loc := owner.post(dataPath, form)
	if code != http.StatusSeeOther || !strings.Contains(loc, "done=saved") {
		t.Fatalf("the save: %d %s\n%s", code, loc, body)
	}
	if now, _ := a.auth.Load(ctx, member.ID()); now.String("name") != "Beatrice" || !runtime.CheckPassword(now, "pw", "long enough pw") {
		t.Fatalf("after the save: %v", now.Values)
	}
	// a save the model refuses
	form.Set("email", "admin@example.com")
	if _, body, _ := owner.post(dataPath, form); !strings.Contains(body, "is already taken") {
		t.Fatalf("a taken value:\n%s", body)
	}

	// in the Admins page's list of sections, for owners only
	if _, body, _ := owner.get(adminsPath); !strings.Contains(body, "<td>Data Manager</td><td>owners only (level 0)</td>") {
		t.Fatalf("the Admins page:\n%s", body)
	}
}

// adminNav puts Service Configuration, Specification and the Data Manager under Advanced,
// at the end — after the app's own sections and the Stats menu — and leaves
// the rest as it was; admin.yaml sets the Data Manager's level by its path.
func TestAdminNav(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "admin.yaml"), []byte("sections:\n  - {label: Orders, path: /admin/orders}\n  - {path: /admin/data, level: 3}\n"), 0o644)
	sections, err := loadAdminSections(dir, nil, adminsPath, specPath, "", "", "", "", "", "", dataPath, statsServerPath, waitingPath, "", "")
	if err != nil {
		t.Fatal(err)
	}
	nav := adminNav(sections, specPath, dataPath, statsServerPath, waitingPath, "", "")
	if len(nav) != len(sections)-3 || nav[len(nav)-3].Label != "Orders" {
		t.Fatalf("the navigation: %+v", nav)
	}
	// Specification is under Advanced, not a section of the bar
	for _, n := range nav {
		if n.Label == "Specification" {
			t.Fatalf("Specification is in the bar: %+v", nav)
		}
	}
	// Stats is a menu of its own, before Advanced: Server in it, every admin's
	if st := nav[len(nav)-2]; st.Label != "Stats" || st.URL != statsServerPath || st.Level != 0 || len(st.Sub) != 2 || st.Sub[0].Label != "Server" || st.Sub[1].Label != "Waiting saves" || st.Sub[1].Level != servicesLevel {
		t.Fatalf("Stats: %+v", st)
	}
	adv := nav[len(nav)-1]
	if adv.Label != "Advanced" || adv.URL != servicesPath || len(adv.Sub) != 3 ||
		adv.Sub[0].Label != "Service Configuration" || adv.Sub[0].URL != servicesPath || adv.Sub[0].Level != servicesLevel ||
		adv.Sub[1].Label != "Specification" || adv.Sub[1].URL != specPath || adv.Sub[1].Level != servicesLevel ||
		adv.Sub[2].Label != "Data Manager" || adv.Sub[2].URL != dataPath || adv.Sub[2].Level != 3 {
		t.Fatalf("Advanced: %+v", adv)
	}
	for _, n := range nav[:len(nav)-2] {
		if n.URL == dataPath || n.URL == servicesPath || len(n.Sub) > 0 {
			t.Fatalf("the Data Manager beside the menu: %+v", nav)
		}
	}
}

// admin.yaml's roles give an app's section to the accounts of those roles;
// the server's own sections take none.
func TestAdminSectionRolesLoaded(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "admin.yaml"), []byte("sections:\n  - {label: Content, path: /content, roles: [editor]}\n"), 0o644)
	sections, err := loadAdminSections(dir, nil, adminsPath, specPath, "", "", "", "", "", "", dataPath, statsServerPath, waitingPath, "", "")
	if err != nil {
		t.Fatal(err)
	}
	last := sections[len(sections)-1]
	if last.URL != "/content" || len(last.Roles) != 1 || last.Roles[0] != "editor" {
		t.Fatalf("%+v", last)
	}
	os.WriteFile(filepath.Join(dir, "admin.yaml"), []byte("sections:\n  - {path: /admin/data, roles: [editor]}\n"), 0o644)
	if _, err := loadAdminSections(dir, nil, adminsPath, specPath, "", "", "", "", "", "", dataPath, statsServerPath, waitingPath, "", ""); err == nil || !strings.Contains(err.Error(), "takes no roles") {
		t.Fatalf("a server's section given a role: %v", err)
	}
}

// Every app has its diagrams in the admin area, for admins alone, and the
// Specification page links them.
func TestDiagramsInTheAdminArea(t *testing.T) {
	a, srv := newTestApp(t)
	if a.cfg.UMLPath != "/admin/diagrams" || !a.cfg.UMLAdmins {
		t.Fatalf("the diagrams' place: %q, admins only %v", a.cfg.UMLPath, a.cfg.UMLAdmins)
	}
	if code, _, _ := newBrowser(t, srv).get("/admin/diagrams"); code == http.StatusOK {
		t.Fatalf("a visitor reads the diagrams: %d", code)
	}
}
