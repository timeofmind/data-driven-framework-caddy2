package app

import (
	"bytes"
	"context"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/ux"
	"github.com/timeofmind/data-driven-framework-listeners/imagefetch"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Every app has an imagefetch listener — its own, or the one the handler
// adds — and the Media page's "from an address" asks it: what it gives is
// put in the library as an uploaded file is, and what it refuses (not a
// picture, not https) is said to the admin, with nothing kept.
func TestMediaFetch(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	f := newFakeMedia(t)
	dir := servicesFixture(t, true)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		MediaURL: f.srv.URL, MediaToken: "dmt_node"}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	defer srv.Close()
	defer a.Close()

	// the listener is there though the routing names none; its fetches are
	// answered here
	var pic bytes.Buffer
	png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 4, 3)))
	asked := []string{}
	endpointOf[*imagefetch.Fetcher](t, a, imageFetchName).Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.String())
		body, ctype := pic.Bytes(), "image/png"
		if strings.Contains(r.URL.Path, "page") {
			body, ctype = []byte("<html><body>not a picture</body></html>"), "text/html"
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {ctype}}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	})}

	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	_, body, _ := b.get("/admin/media")
	m := dataCSRF.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no CSRF token on the page")
	}
	csrf := m[1]
	if !strings.Contains(body, `id="dd-media-url"`) {
		t.Error("the page has no field for a picture's address")
	}

	code, out := b.call("POST", "/_dd/media/fetch", `{"url":"https://pictures.example/shots/Lemon%20Tart.png?w=800","alt":"A lemon tart"}`, csrf, nil)
	if code != 200 || !strings.Contains(out, `"status":"ready"`) {
		t.Fatalf("fetching a picture: %d %s", code, out)
	}
	if len(asked) != 1 || len(f.slots) != 1 || len(f.uploaded) != 1 || len(f.completed) != 1 {
		t.Fatalf("asked %v, slots %d, uploaded %d, completed %v", asked, len(f.slots), len(f.uploaded), f.completed)
	}
	if s := f.slots[0]; s["filename"] != "Lemon-Tart.png" || s["content_type"] != "image/png" || s["alt"] != "A lemon tart" || s["login"] != "Admin" || s["size"] != float64(pic.Len()) {
		t.Errorf("the slot asked for: %v", s)
	}
	if !bytes.Equal(f.uploaded[0], pic.Bytes()) {
		t.Error("what reached the bucket is not the picture")
	}

	// not a picture: said, and nothing kept
	code, out = b.call("POST", "/_dd/media/fetch", `{"url":"https://pictures.example/page.html"}`, csrf, nil)
	if code != http.StatusUnprocessableEntity || len(f.slots) != 1 {
		t.Errorf("a page that is not a picture: %d %s (slots %d)", code, out, len(f.slots))
	}
	// not https: the listener's refusal
	code, out = b.call("POST", "/_dd/media/fetch", `{"url":"http://pictures.example/a.png"}`, csrf, nil)
	if code != http.StatusUnprocessableEntity || len(asked) != 2 {
		t.Errorf("a plain http address: %d %s (asked %v)", code, out, asked)
	}
	if code, _ = b.call("POST", "/_dd/media/fetch", `{"url":""}`, csrf, nil); code != http.StatusBadRequest {
		t.Errorf("no address: %d", code)
	}
	// admins only, with the CSRF token
	if code, _ = b.call("POST", "/_dd/media/fetch", `{"url":"https://pictures.example/a.png"}`, "", nil); code != http.StatusForbidden {
		t.Errorf("without the CSRF token: %d", code)
	}
	member := newBrowser(t, srv)
	member.signup("mo@example.com", "Mo")
	if code, _ = member.call("POST", "/_dd/media/fetch", `{"url":"https://pictures.example/a.png"}`, csrf, nil); code == 200 || len(f.slots) != 1 {
		t.Errorf("a member fetched a picture: %d", code)
	}
}

// The handler adds its imagefetch listener only when the routing has none.
func TestImageFetchRoute(t *testing.T) {
	rt := &routing.Routing{}
	imageFetchRoute(rt)
	if cfg := rt.Listeners[imageFetchName]; cfg.Type != "imagefetch" || imageFetcher(rt) != imageFetchName {
		t.Fatalf("listeners: %v", rt.Listeners)
	}
	own := &routing.Routing{Listeners: map[string]listener.Config{"pictures": {Name: "pictures", Type: "imagefetch"}, "db": {Name: "db", Type: "sqlite"}}}
	imageFetchRoute(own)
	if len(own.Listeners) != 2 || imageFetcher(own) != "pictures" {
		t.Errorf("an app's own listener was added to: %v", own.Listeners)
	}
}

func TestFetchedName(t *testing.T) {
	for addr, want := range map[string]string{
		"https://x.example/shots/Lemon%20Tart.JPEG?w=1": "Lemon-Tart.jpg",
		"https://x.example/":                            "picture.jpg",
		"https://x.example/a/b/../../etc/passwd":        "passwd.jpg",
		"https://x.example/<script>.png":                "script.jpg",
	} {
		if got := fetchedName(addr, "jpeg"); got != want {
			t.Errorf("%s: %q, not %q", addr, got, want)
		}
	}
}

// No page of an app's may show a class of the framework's own.
func TestNoFrameworkViews(t *testing.T) {
	site := &ux.Site{Pages: []*ux.Page{{Name: "home", Views: []*ux.View{{Name: "walks", Data: &ux.Data{Class: "Walk"}}, {Name: "text"}}}}}
	if err := noFrameworkViews(site); err != nil {
		t.Errorf("an app's own classes: %v", err)
	}
	site.Pages[0].Views = append(site.Pages[0].Views, &ux.View{Name: "links", Data: &ux.Data{Class: "FrameworkAdminLink"}})
	if err := noFrameworkViews(site); err == nil || !strings.Contains(err.Error(), "page home: view links shows FrameworkAdminLink") {
		t.Errorf("a page showing the admins' links: %v", err)
	}
}
