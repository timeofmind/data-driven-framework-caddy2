package app

import (
	"context"
	"database/sql"
	webux "github.com/timeofmind/data-driven-framework-go/web-ux"
	"io"
	"log/slog"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// On MariaDB (DDF_TEST_MYSQL_DSN): a change the database refuses for good
// after the save was answered — here a value longer than the column, as the
// table was narrowed beneath the app — is let go, and the browser that made
// it is told on its next page, by the dd_refused cookie; another browser is
// told nothing.
func TestRefusedChangeIsToldToItsBrowser(t *testing.T) {
	dsn := os.Getenv("DDF_TEST_MYSQL_DSN")
	if dsn == "" {
		t.Skip("DDF_TEST_MYSQL_DSN not set")
	}
	resetMySQL(t, dsn)
	a, err := New(context.Background(), Config{AppDir: fixtureApp, Driver: "mysql", DSN: dsn, LogDir: t.TempDir(),
		Admins: []string{"admin@example.com"}, UploadDir: t.TempDir(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	ann, bob := newBrowser(t, srv), newBrowser(t, srv)
	ann.signup("ann@example.com", "Ann")
	bob.signup("bob@example.com", "Bob")
	ok := ann.create("/c/routes/new", url.Values{"name": {"Loop"}, "distance_km": {"5"}})

	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("ALTER TABLE routes MODIFY name VARCHAR(5)"); err != nil {
		t.Fatal(err)
	}
	bad := ann.create("/c/routes/new", url.Values{"name": {"Harbour walk"}, "distance_km": {"8"}})

	told := func(b *browser) string {
		u, _ := url.Parse(b.base)
		for _, c := range b.c.Jar.Cookies(u) {
			if c.Name == webux.RefusedCookie {
				v, _ := url.QueryUnescape(c.Value)
				return v
			}
		}
		return ""
	}
	var said string
	for i := 0; i < 100 && said == ""; i++ {
		time.Sleep(50 * time.Millisecond)
		ann.get("/c/routes")
		said = told(ann)
	}
	if !strings.Contains(said, "The 'routes' record could not be stored.") {
		t.Fatalf("ann was not told: %q", said)
	}
	bob.get("/c/routes")
	if s := told(bob); s != "" {
		t.Errorf("bob was told of ann's change: %q", s)
	}
	if code, _, _ := ann.get(bad); code != 404 {
		t.Errorf("the refused record: %d, want 404 (let go)", code)
	}
	if code, _, _ := ann.get(ok); code != 200 {
		t.Errorf("the stored record: %d", code)
	}
}
