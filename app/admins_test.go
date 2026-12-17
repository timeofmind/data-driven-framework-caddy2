package app

import (
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Admins page is the admin package's: the configuration's logins are the
// owners (level 0); admins added there by login with a level are kept in the
// app's data (DdAdmin) and reach the sections whose level is above their
// own. An admin adds only admins of less authority than theirs.
func TestAdminsPage(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	os.WriteFile(filepath.Join(dir, "admin.yaml"), []byte("sections:\n  - {label: Walks, path: /c/walks, level: 3}\n"), 0o644)
	_, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
	owner, bea, cat := newBrowser(t, srv), newBrowser(t, srv), newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")
	cat.signup("cat@example.com", "Cat")

	for _, p := range []string{"/admin/admins", "/admin/services", "/admin/media", "/c/walks"} {
		if code, _, _ := bea.get(p); code != http.StatusForbidden && code != http.StatusSeeOther {
			t.Fatalf("a member at %s: %d", p, code)
		}
	}
	code, body, _ := owner.get("/admin/admins")
	if code != http.StatusOK || !strings.Contains(body, "Add admin") || !strings.Contains(body, ">Admins</a>") {
		t.Fatalf("the owner's page: %d\n%s", code, body)
	}
	add := func(b *browser, login, level string) (int, string) {
		code, body, _ := b.post("/admin/admins", url.Values{"_view": {"admins_add"}, "login": {login}, "level": {level}})
		return code, body
	}
	if code, body := add(owner, "bea@example.com", "1"); code != http.StatusSeeOther {
		t.Fatalf("adding bea: %d\n%s", code, extractAlert(body))
	}
	for _, p := range []string{"/admin/admins", "/admin/services", "/admin/media", "/c/walks"} {
		if code, _, _ := bea.get(p); code != http.StatusOK {
			t.Fatalf("a level-1 admin at %s: %d", p, code)
		}
	}
	// Bea gives no level as high as her own; she gives Cat level 3.
	if code, _ := add(bea, "cat@example.com", "1"); code == http.StatusSeeOther {
		t.Fatal("bea gave her own level")
	}
	if code, body := add(bea, "cat@example.com", "3"); code != http.StatusSeeOther {
		t.Fatalf("bea adding cat: %d\n%s", code, extractAlert(body))
	}
	if code, _, _ := cat.get("/admin/media"); code != http.StatusOK {
		t.Fatalf("cat at media: %d", code)
	}
	if code, _, h := cat.get("/admin/services"); code != http.StatusSeeOther || h.Get("Location") != "/admin/media" {
		t.Fatalf("cat at services: %d %s", code, h.Get("Location"))
	}
	if code, _, _ := cat.get("/admin/admins"); code == http.StatusOK {
		t.Fatal("cat, level 3, at the Admins page")
	}
	if code, _, _ := cat.get("/c/walks"); code != http.StatusForbidden {
		t.Fatalf("cat at a level-3 section: %d", code)
	}
	if _, body, _ := owner.get("/admin/admins"); !strings.Contains(body, "cat@example.com") || !strings.Contains(body, "invited") && !strings.Contains(body, "added") {
		t.Fatalf("the changes:\n%s", body)
	}
	// An admin signs in by a link of their own, not at the public page.
	fresh := newBrowser(t, srv)
	if code, _, _ := fresh.post("/login", url.Values{"login": {"bea@example.com"}, "password": {"long enough pw"}}); code != http.StatusForbidden {
		t.Fatalf("an admin at the public sign-in page: %d", code)
	}
}

// An account made by plain sign-up with a login invited on the Admins page
// is not an admin: the invitation waits for its own link.
func TestAdminInvitationNotBySignup(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	_, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	if code, body, _ := owner.post("/admin/admins", url.Values{"_view": {"admins_add"}, "login": {"gil@example.com"}, "level": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("inviting gil: %d\n%s", code, extractAlert(body))
	}
	someone := newBrowser(t, srv)
	someone.signup("gil@example.com", "Not Gil")
	if code, _, _ := someone.get("/admin/media"); code != http.StatusForbidden {
		t.Fatalf("an account made by plain sign-up with an invited login: %d", code)
	}
}
