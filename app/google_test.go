package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
	googlel "github.com/timeofmind/data-driven-framework-listeners/google"
	"github.com/timeofmind/data-driven-framework-listeners/google/googletest"
)

// Stats → Google is the google package's (docs/google-as-package.md), which
// a live app's host takes: the tag drawn on a visitor's pages from its
// settings record, connecting through the package's pages with the listener
// making Google's address and trading the code, the property chosen, the
// site verified for Search Console by itself, the figures read kept as
// records the page draws, and disconnecting. The listener asks a stand-in
// for Google (googletest).
func TestGoogle(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	fake, gsrv := googletest.Start(t, nil)
	service, client := googlel.Service, googlel.Client
	googlel.Service = googlel.Addresses{Token: gsrv.URL + "/token", Revoke: gsrv.URL + "/revoke", Admin: gsrv.URL + "/admin", Data: gsrv.URL + "/data", API: gsrv.URL + "/api"}
	googlel.Client = gsrv.Client()
	t.Cleanup(func() { googlel.Service, googlel.Client = service, client })

	ctx := context.Background()
	// the site's address, which a live app has: the stand-in's stream is at it
	dir := servicesFixture(t, true)
	a, err := New(ctx, Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		BaseURL: "https://club.org", TokenKey: []byte("a-token-key-shared-by-the-nodes"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	turn := 0
	askUntil := func(what string, done func() bool) {
		t.Helper()
		for i := 0; i < 100 && !done(); i++ {
			turn++
			a.Reg.AskDue(ctx, time.Now().Add(time.Duration(turn)*time.Hour))
			time.Sleep(20 * time.Millisecond)
		}
		if !done() {
			t.Fatalf("%s: not so after asking", what)
		}
	}
	google := func() *runtime.Record {
		t.Helper()
		r, err := a.Reg.Single(ctx, "DdGoogle")
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	until := func(what string, done func() bool) {
		t.Helper()
		for i := 0; i < 250 && !done(); i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if !done() {
			t.Fatalf("%s: not so", what)
		}
	}
	visitor := newBrowser(t, srv)
	if _, body, hd := visitor.get("/"); strings.Contains(body, "analytics.js") || strings.Contains(hd.Get("Content-Security-Policy"), "googletagmanager") {
		t.Fatal("a tag with no measurement ID")
	}

	admin := newBrowser(t, srv)
	admin.owner("admin@example.com", "Admin")
	askUntil("how the site stands", func() bool {
		s, err := a.Reg.Single(ctx, "DdGoogleState")
		return err == nil && s.String("callback") != ""
	})
	code, body, _ := admin.get("/admin/stats/google")
	if code != http.StatusOK || !strings.Contains(body, "OAuth client") || !strings.Contains(body, "Nothing is being counted") {
		t.Fatalf("Stats → Google, nothing set up: %d\n%s", code, body)
	}

	// The tag: on a visitor's pages, not in the admin area.
	if code, body, _ := admin.post("/admin/stats/google", url.Values{"_view": {"google_tag"}, "measurement_id": {"G-ABC1234"}, "tag": {"on"}, "consent": {"regional"}}); code != http.StatusSeeOther {
		t.Fatalf("saving the tag: %d\n%s", code, extractAlert(body))
	}
	_, body, hd := visitor.get("/")
	if !strings.Contains(body, `content="G-ABC1234"`) || !strings.Contains(body, "/_dd/analytics.js") || !strings.Contains(body, `content="regional"`) ||
		!strings.Contains(hd.Get("Content-Security-Policy"), "https://www.googletagmanager.com") {
		t.Fatalf("the tag on a visitor's page:\n%s\n%s", hd.Get("Content-Security-Policy"), body)
	}
	if code, js, _ := visitor.get("/_dd/analytics.js"); code != http.StatusOK || !strings.Contains(js, "ga-measurement-id") {
		t.Fatalf("analytics.js: %d", code)
	}
	if _, body, _ := admin.get("/admin/stats/google"); strings.Contains(body, "/_dd/analytics.js") {
		t.Fatal("the tag in the admin area")
	}

	// Their own client, then connecting: the button, Google, the way back.
	if code, body, _ := admin.post("/admin/stats/google", url.Values{"_view": {"google_client"}, "client_id": {"cid"}, "client_secret": {"csecret"}}); code != http.StatusSeeOther {
		t.Fatalf("saving the client: %d\n%s", code, extractAlert(body))
	}
	code, body, to := admin.post("/admin/stats/google", url.Values{"_view": {"google_connect"}})
	if code != http.StatusSeeOther || !strings.HasPrefix(to, "/admin/stats/google/connect/") {
		t.Fatalf("connecting: %d %q\n%s", code, to, extractAlert(body))
	}
	var consent string
	for i := 0; i < 100 && !strings.HasPrefix(consent, googlel.AuthURL); i++ { // the page waits for the listener's address
		_, _, hd = admin.get(to)
		consent = hd.Get("Location")
		time.Sleep(20 * time.Millisecond)
	}
	gu, err := url.Parse(consent)
	if err != nil || !strings.HasPrefix(consent, googlel.AuthURL) || gu.Query().Get("client_id") != "cid" || gu.Query().Get("redirect_uri") != "https://club.org/admin/stats/google/back" {
		t.Fatalf("on to Google: %q", consent)
	}
	back := "/admin/stats/google/back?state=" + url.QueryEscape(gu.Query().Get("state")) + "&code=the-code"
	code, _, hd = admin.get(back)
	for i := 0; i < 100 && code == http.StatusOK; i++ { // the way back waits for the listener's trade
		time.Sleep(20 * time.Millisecond)
		code, _, hd = admin.get(back)
	}
	if code/100 != 3 || hd.Get("Location") != "/admin/stats/google" {
		cs, _ := a.Reg.MustClass("DdGoogleConnect").List(ctx, runtime.Query{})
		for _, c := range cs {
			t.Logf("connect: %v", c.Values)
		}
		t.Fatalf("back from Google: %d %q %v", code, hd.Get("Location"), fake.Calls())
	}
	if google().Values["refresh_token"] == nil {
		t.Fatal("the grant is not on the settings record")
	}
	// A grant given: the site verified for Search Console, by itself, its
	// proof on the home page.
	until("Search Console verified", func() bool { return google().String("search_property") == "https://club.org/" })
	if g := google(); g.String("search_proof") != "meta-proof" || g.String("search_state") != "verified" {
		t.Fatalf("Search Console: %v", g.Values)
	}
	if _, body, _ := visitor.get("/"); !strings.Contains(body, `content="meta-proof"`) {
		t.Error("the proof on the home page")
	}

	// The account's streams, the site's own found; its figures read.
	askUntil("the site's own stream", func() bool {
		s, err := a.Reg.Single(ctx, "DdGoogleState")
		return err == nil && s.String("site_property") == "properties/1"
	})
	askUntil("the figures", func() bool {
		n, _ := a.Reg.MustClass("DdGoogleTop").Count(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("list", "pages")}})
		return n > 0
	})
	if code, body, _ := admin.get("/admin/stats/google"); code != http.StatusOK || !strings.Contains(body, "the site’s own stream, G-ABC123") {
		t.Fatalf("the site's own stream: %d\n%s", code, body)
	}
	// One chosen: it is the one read from.
	st, err := a.Reg.MustClass("DdGoogleStream").First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("name", "G-ABC123")}})
	if err != nil {
		t.Fatal(err)
	}
	if code, body, _ := admin.post("/admin/stats/google", url.Values{"_view": {"google_choose"}, "stream_id": {strconv.FormatInt(st.ID(), 10)}}); code != http.StatusSeeOther {
		t.Fatalf("choosing the stream: %d\n%s", code, extractAlert(body))
	}
	if g := google(); g.String("property") != "properties/1" || g.String("measurement_id") != "G-ABC123" {
		t.Fatalf("the stream chosen: %v", g.Values)
	}
	code, body, _ = admin.get("/admin/stats/google")
	for _, want := range []string{"Connected as owner@example.com", "/about", "chess club", "Verified: https://club.org/"} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("Stats → Google, connected: %d, no %q", code, want)
		}
	}
	if t.Failed() {
		t.Log(body)
		t.FailNow()
	}

	// Disconnecting: the grant ended at Google and forgotten here.
	if code, body, _ := admin.post("/admin/stats/google", url.Values{"_view": {"google_disconnect"}}); code != http.StatusSeeOther {
		t.Fatalf("disconnecting: %d\n%s", code, extractAlert(body))
	}
	until("the grant forgotten", func() bool { return google().Values["refresh_token"] == nil })
	if fake.Called("POST /revoke") != 1 || google().Values["search_property"] != nil {
		t.Errorf("Google told: %v; %v", fake.Calls(), google().Values)
	}
}

// A preview has no Google: no page, no tag, no listener.
func TestGooglePreview(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("k"), Staging: "preview", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if _, err := a.Reg.Class("DdGoogle"); err == nil {
		t.Error("a preview with the google package")
	}
}

// What an owner set on the handler's Stats → Google page — the google
// listener's settings rows and _google_search — is moved to the package's
// record as a node starts, and the rows taken away.
func TestGoogleSettingsMoved(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	ctx := context.Background()
	key := []byte("a-token-key-shared-by-the-nodes")
	a, _ := newServicesApp(t, servicesFixture(t, true), key)
	h := a.Reg.MustClass(settingsClassName)
	for _, row := range [][3]string{{"google", "measurement_id", "G-OLD1234"}, {"google", "tag", "off"}, {"google", "consent", "none"},
		{"google", "track_admins", "yes"}, {"google", "refresh_token", "1//old"}, {"google", "property", "properties/9"},
		{"google", "search_property", "sc-domain:club.org"}, {"google", "account_email", "o@club.org"},
		{"_google_search", "method", "DNS_TXT"}, {"_google_search", "proof", "google-site-verification=x"}} {
		r := h.New(map[string]any{"listener": row[0], "setting": row[1], "value": row[2]})
		if row[1] == "refresh_token" {
			r.Values["value"], r.Values["secret_value"], r.Values["secret"] = nil, row[2], true
		}
		if err := h.Save(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	moveStoredSettings(ctx, a.Reg, key, a.log)
	g, err := a.Reg.Single(ctx, "DdGoogle")
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]any{"measurement_id": "G-OLD1234", "tag": "off", "consent": "none", "track_admins": true, "property": "properties/9",
		"search_property": "sc-domain:club.org", "search_state": "verified", "search_method": "DNS_TXT", "search_proof": "google-site-verification=x"} {
		if got := g.Values[k]; got != want {
			t.Errorf("%s = %v, want %v", k, got, want)
		}
	}
	if got := a.Reg.Settings("dd_google")["refresh_token"]; got != "1//old" {
		t.Errorf("the listener's grant after the move: %q", got)
	}
	for _, ln := range []string{"google", "_google_search"} {
		if left, _ := h.List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", ln)}}); len(left) != 0 {
			t.Errorf("%d %s rows left", len(left), ln)
		}
	}
}

// A look an owner committed on the handler's Look & Feel page (_look: words
// and numbers) is moved to the admin package's DdLook, and laid over the
// app's pages from there.
func TestLookSettingsMoved(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	ctx := context.Background()
	key := []byte("a-token-key-shared-by-the-nodes")
	a, _ := newServicesApp(t, servicesFixture(t, true), key)
	h := a.Reg.MustClass(settingsClassName)
	for _, row := range [][2]string{{"words", `{"scheme":"dark"}`}, {"numbers", `{"radius":0.5}`}} {
		if err := h.Save(ctx, h.New(map[string]any{"listener": "_look", "setting": row[0], "value": row[1]})); err != nil {
			t.Fatal(err)
		}
	}
	moveStoredSettings(ctx, a.Reg, key, a.log)
	look, err := a.Reg.Single(ctx, "DdLook")
	if err != nil {
		t.Fatal(err)
	}
	if look.String("words") != `{"scheme":"dark"}` || look.String("numbers") != `{"radius":0.5}` {
		t.Errorf("the look after the move: %v", look.Values)
	}
	if left, _ := h.List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", "_look")}}); len(left) != 0 {
		t.Errorf("%d _look rows left", len(left))
	}
}
