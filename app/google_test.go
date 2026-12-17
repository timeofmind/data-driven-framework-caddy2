package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-listeners/google"
)

// googleFake is Google's token endpoint and APIs as far as the page uses them.
type googleFake struct {
	mu       sync.Mutex
	calls    map[string]int
	revoked  bool
	unproven bool
	redirect string // the redirect_uri an exchange must name, when not the app's own callback
}

func (f *googleFake) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[path]
}

func (f *googleFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls[r.URL.Path]++
	say := func(status int, v any) { w.WriteHeader(status); json.NewEncoder(w).Encode(v) }
	vals := func(vs ...string) []map[string]string {
		out := []map[string]string{}
		for _, v := range vs {
			out = append(out, map[string]string{"value": v})
		}
		return out
	}
	row := func(dims []string, vs ...string) map[string]any {
		return map[string]any{"dimensionValues": vals(dims...), "metricValues": vals(vs...)}
	}
	p := r.URL.Path
	switch {
	case p == "/token":
		form, _ := url.ParseQuery(string(raw))
		if form.Get("client_id") != "hosting-client" || form.Get("client_secret") != "hosting-secret" {
			say(401, map[string]string{"error": "invalid_client"})
			return
		}
		if form.Get("grant_type") == "authorization_code" {
			if form.Get("code") != "the-code" || form.Get("code_verifier") == "" || (f.redirect == "" && !strings.HasSuffix(form.Get("redirect_uri"), googleCallbackPath)) ||
				(f.redirect != "" && form.Get("redirect_uri") != f.redirect) {
				say(400, map[string]string{"error": "invalid_grant"})
				return
			}
			claims, _ := json.Marshal(map[string]string{"email": "owner@example.com"})
			say(200, map[string]any{"access_token": "at", "expires_in": 3600, "refresh_token": "the-grant", "id_token": "x." + base64.RawURLEncoding.EncodeToString(claims) + ".y"})
			return
		}
		if f.revoked || form.Get("refresh_token") != "the-grant" {
			say(400, map[string]string{"error": "invalid_grant"})
			return
		}
		say(200, map[string]any{"access_token": "at", "expires_in": 3600})
	case p == "/revoke":
		f.revoked = true
		say(200, map[string]any{})
	case r.Header.Get("Authorization") != "Bearer at":
		say(401, map[string]any{"error": map[string]any{"message": "invalid credentials"}})
	case p == "/admin/accountSummaries":
		say(200, map[string]any{"accountSummaries": []any{map[string]any{"account": "accounts/9", "displayName": "The Club",
			"propertySummaries": []any{map[string]any{"property": "properties/1", "displayName": "Club site"}}}}})
	case p == "/admin/properties/1/dataStreams":
		say(200, map[string]any{"dataStreams": []any{map[string]any{"name": "properties/1/dataStreams/5", "type": "WEB_DATA_STREAM", "displayName": "Web",
			"webStreamData": map[string]string{"measurementId": "G-SITE1", "defaultUri": "https://www.club.org"}}}})
	case p == "/api/siteVerification/v1/token" && strings.Contains(string(raw), "DNS_TXT"):
		say(200, map[string]string{"token": "google-site-verification=dns-proof"})
	case p == "/api/siteVerification/v1/token":
		say(200, map[string]string{"token": `<meta name="google-site-verification" content="meta-proof" />`})
	case p == "/api/siteVerification/v1/webResource":
		if f.unproven {
			say(400, map[string]any{"error": map[string]any{"message": "The necessary verification token could not be found on your site."}})
			return
		}
		say(200, map[string]any{"id": "x"})
	case r.Method == http.MethodPut && strings.HasPrefix(p, "/api/webmasters/v3/sites/"):
		w.WriteHeader(204)
	case p == "/data/properties/1:batchRunReports":
		say(200, map[string]any{"reports": []any{
			map[string]any{"rows": []any{row(nil, "120", "150", "400", "3600", "100")}},
			map[string]any{"rows": []any{row(nil, "100", "110", "300", "1000", "50")}},
			map[string]any{"rows": []any{row([]string{"20261201"}, "20")}},
			map[string]any{"rows": []any{row([]string{"Home", "/"}, "200")}},
			map[string]any{"rows": []any{row([]string{"google"}, "80")}}}})
	case p == "/data/properties/1:runReport":
		say(200, map[string]any{"rows": []any{row([]string{"Organic Search"}, "70")}})
	case strings.HasSuffix(p, "/searchAnalytics/query"):
		say(200, map[string]any{"rows": []any{map[string]any{"keys": []string{"chess club"}, "clicks": 40, "impressions": 800, "ctr": 0.05, "position": 4.5}}})
	default:
		say(404, map[string]any{"error": map[string]any{"message": "no such method " + p}})
	}
}

// Stats → Google. An app whose routing names a google listener has the page:
// every admin's, with connecting and the settings the owners'. A measurement
// ID puts the site's own tag on the pages a visitor sees — never the admin
// area's, an error page or a signed-in admin's — and opens the page policy to
// Google's hosts only while it is on. Connecting is Google's consent and
// back; the grant is kept sealed, the site's own stream chosen and the site
// verified for Search Console by itself; the figures are the listener's
// answers, kept an hour; disconnecting ends the grant and leaves the tag.
func TestGooglePage(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	fake := &googleFake{calls: map[string]int{}}
	gs := httptest.NewServer(fake)
	defer gs.Close()
	was, wasClient := google.Service, google.Client
	google.Service = google.Addresses{Token: gs.URL + "/token", Revoke: gs.URL + "/revoke", Admin: gs.URL + "/admin", Data: gs.URL + "/data", API: gs.URL + "/api"}
	google.Client = gs.Client()
	defer func() { google.Service, google.Client = was, wasClient }()

	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	os.WriteFile(filepath.Join(dir, "routing", "google.yaml"), []byte("listeners:\n  google: {type: google, site: \"https://club.org/\"}\n"), 0o644)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		GoogleClientID: "hosting-client", GoogleClientSecret: "hosting-secret"}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	ctx := context.Background()
	owner, bea, visitor := newBrowser(t, srv), newBrowser(t, srv), newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	// the page: an admin's, under Stats beside Server; not on Service Configuration
	if code, _, _ := bea.get(googlePath); code != http.StatusForbidden {
		t.Fatalf("a member at the Google page: %d", code)
	}
	code, body, _ := owner.get(googlePath)
	if code != http.StatusOK || !strings.Contains(body, "<h1>Google</h1>") || !strings.Contains(body, `href="/_dd/google/connect"`) || strings.Contains(body, `name="client_secret"`) ||
		!strings.Contains(body, `<a href="/admin/stats/server">Server</a><a href="/admin/stats/waiting">Waiting saves</a><a href="/admin/stats/google" class="active">Google</a>`) || strings.Contains(body, "google-figures") {
		t.Fatalf("the Google page: %d\n%s", code, body)
	}
	if _, body, _ := owner.get(servicesPath); strings.Contains(body, `id="svc-google"`) {
		t.Error("Service Configuration lists the google listener: its page is its own")
	}

	// no tag, and a closed policy, until there is a measurement ID
	code, body, hd := visitor.get("/")
	if code != http.StatusOK || strings.Contains(body, "dd-analytics") || strings.Contains(hd.Get("Content-Security-Policy"), "google") {
		t.Fatalf("a page before the tag: %d %s", code, hd.Get("Content-Security-Policy"))
	}
	if code, body, _ := owner.post(googlePath, url.Values{"op": {"tag"}, "measurement_id": {"UA-123"}}); code != http.StatusOK || !strings.Contains(body, "A measurement ID is written G-") {
		t.Fatalf("a measurement ID that is not one: %d", code)
	}
	if code, _, _ := bea.post(googlePath, url.Values{"op": {"tag"}, "measurement_id": {"G-EVIL1"}, "_csrf": {bea.csrf("/")}}); code != http.StatusForbidden {
		t.Fatalf("a member setting the tag: %d", code)
	}
	if code, _, loc := owner.post(googlePath, url.Values{"op": {"tag"}, "measurement_id": {"g-abc123"}, "tag": {"on"}, "consent": {"ask"}}); code != http.StatusSeeOther || !strings.Contains(loc, "done=") {
		t.Fatalf("setting the tag: %d %s", code, loc)
	}
	_, body, hd = visitor.get("/")
	policy := hd.Get("Content-Security-Policy")
	if !strings.Contains(body, `<meta name="dd-analytics" content="{&#34;id&#34;:&#34;G-ABC123&#34;,&#34;consent&#34;:&#34;ask&#34;,&#34;bar&#34;:true}">`) || !strings.Contains(body, `/_dd/analytics.`) ||
		strings.Contains(body, "googletagmanager") {
		t.Fatalf("a visitor's page with the tag:\n%s", body[:strings.Index(body, "</head>")+7])
	}
	if !strings.Contains(policy, "script-src 'self' https://www.googletagmanager.com;") || !strings.Contains(policy, "connect-src 'self' https://*.google-analytics.com") ||
		!strings.Contains(policy, "https://*.analytics.google.com") || strings.Contains(policy, "'unsafe-inline'") {
		t.Errorf("the policy while the tag is on: %s", policy)
	}
	for _, who := range []struct {
		b    *browser
		path string
		why  string
	}{{owner, "/", "a signed-in admin"}, {owner, googlePath, "the admin area"}, {visitor, "/no-such-page", "an error page"}} {
		if _, body, _ := who.b.get(who.path); strings.Contains(body, "dd-analytics") {
			t.Errorf("%s has the tag", who.why)
		}
	}
	// a member is a visitor like any other
	if _, body, _ := bea.get("/"); !strings.Contains(body, "dd-analytics") {
		t.Error("a member's page has no tag")
	}
	// asked where the law requires it: by the country an edge says
	owner.post(googlePath, url.Values{"op": {"tag"}, "measurement_id": {"G-ABC123"}, "consent": {"regional"}, "track_admins": {"yes"}})
	for country, bar := range map[string]string{"US": "false", "DE": "true", "": "true"} {
		_, body := visitor.call("GET", "/", "", "", map[string]string{"CF-IPCountry": country})
		if !strings.Contains(body, `&#34;consent&#34;:&#34;regional&#34;,&#34;bar&#34;:`+bar) {
			t.Errorf("a visitor in %q: the bar is not %s", country, bar)
		}
	}
	if _, body, _ := owner.get("/"); !strings.Contains(body, "dd-analytics") {
		t.Error("admins are counted, and an admin's page has no tag")
	}
	// off: no tag, the policy closed again
	owner.post(googlePath, url.Values{"op": {"tag"}, "measurement_id": {"G-ABC123"}, "tag": {"off"}})
	if _, body, hd := visitor.get("/"); strings.Contains(body, "dd-analytics") || strings.Contains(hd.Get("Content-Security-Policy"), "google") {
		t.Error("the tag is off, and a page has it or the policy is open")
	}
	owner.post(googlePath, url.Values{"op": {"tag"}, "measurement_id": {""}, "tag": {"on"}})

	// connecting: to Google's consent with the scopes and a lasting grant asked, and back
	if code, _, _ := bea.get(googleConnectPath); code != http.StatusForbidden {
		t.Fatalf("a member connecting: %d", code)
	}
	code, _, hd = owner.get(googleConnectPath)
	to, _ := url.Parse(hd.Get("Location"))
	q := to.Query()
	if code != http.StatusSeeOther || to.Host != "accounts.google.com" || q.Get("client_id") != "hosting-client" || q.Get("access_type") != "offline" || q.Get("prompt") != "consent" ||
		q.Get("code_challenge_method") != "S256" || q.Get("redirect_uri") != srv.URL+googleCallbackPath || !strings.Contains(q.Get("scope"), "auth/analytics.edit") ||
		!strings.Contains(q.Get("scope"), "auth/webmasters") || !strings.Contains(q.Get("scope"), "auth/siteverification") || q.Get("state") == "" || strings.Contains(hd.Get("Location"), "hosting-secret") {
		t.Fatalf("sent to Google: %d %s", code, hd.Get("Location"))
	}
	if code, _, hd := owner.get(googleCallbackPath + "?state=forged&code=the-code"); code != http.StatusSeeOther || !strings.Contains(hd.Get("Location"), "failed=") {
		t.Fatalf("a return that is not this browser's: %d %s", code, hd.Get("Location"))
	}
	_, _, hd = owner.get(googleConnectPath)
	to, _ = url.Parse(hd.Get("Location"))
	code, _, hd = owner.get(googleCallbackPath + "?code=the-code&state=" + to.Query().Get("state"))
	if code != http.StatusSeeOther || !strings.Contains(hd.Get("Location"), "done=Connected+as+owner%40example.com") {
		t.Fatalf("back from Google: %d %s", code, hd.Get("Location"))
	}
	st, err := a.settingsClass().First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", "google"), runtime.Eq("setting", "refresh_token")}})
	if err != nil || !strings.HasPrefix(st.String("secret_value"), "sealed:v1:") || st.Values["value"] != nil || strings.Contains(st.String("secret_value"), "the-grant") {
		t.Fatalf("the grant, as kept: %v %v", st, err)
	}
	// by itself: the stream that is the site's own, and the site verified by its home page's meta tag
	deadline := time.Now().Add(5 * time.Second)
	for a.googleSettings()["search_property"] == "" && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	s := a.googleSettings()
	if s["property"] != "properties/1" || s["measurement_id"] != "G-SITE1" || s["search_property"] != "https://club.org/" || s["site_verification"] != "meta-proof" || s["account_email"] != "owner@example.com" {
		t.Fatalf("set up by itself: %v", s)
	}
	if _, body, _ := visitor.get("/"); !strings.Contains(body, `<meta name="google-site-verification" content="meta-proof">`) || !strings.Contains(body, "G-SITE1") {
		t.Error("the home page has no proof for Google, or no tag for the stream chosen")
	}
	if _, body, _ := visitor.get("/login"); strings.Contains(body, "google-site-verification") {
		t.Error("the proof is on a page that is not the home page")
	}
	code, body, _ = owner.get(googlePath)
	if code != http.StatusOK || !strings.Contains(body, "as <strong>owner@example.com</strong>") || !strings.Contains(body, `data-dd-c="google-figures"`) || !strings.Contains(body, `"url":"/_dd/google/figures"`) ||
		!strings.Contains(body, "<code>https://club.org/</code> is in the account") || !strings.Contains(body, "/_dd/stats.") || strings.Contains(body, "the-grant") || strings.Contains(body, "hosting-secret") {
		t.Fatalf("the page, connected: %d\n%s", code, body)
	}
	if _, body, _ := owner.get(googlePath + "?choose=1"); !strings.Contains(body, `<option value="properties/1|G-SITE1" selected>Club site · G-SITE1 · https://www.club.org</option>`) || !strings.Contains(body, `<option value="accounts/9">The Club</option>`) {
		t.Errorf("choosing a property:\n%s", body)
	}

	// the figures: every admin's, Google's answer kept an hour
	if code, _, _ := bea.get(googleFiguresPath); code != http.StatusForbidden {
		t.Fatalf("a member asking for the figures: %d", code)
	}
	if code, _, _ := owner.get(googleFiguresPath + "?days=5"); code != http.StatusBadRequest {
		t.Fatalf("a span that is not one: %d", code)
	}
	var said struct {
		At        string
		Analytics struct {
			Days     int
			Totals   struct{ Users, Views, Engagement float64 }
			Previous struct{ Users float64 }
			Pages    []struct{ Name, Detail string }
		}
		Search struct {
			Totals  struct{ Clicks, Impressions float64 }
			Queries []struct{ Name string }
		}
		AnalyticsError string `json:"analytics_error"`
		SearchError    string `json:"search_error"`
	}
	code, body, _ = owner.get(googleFiguresPath + "?days=7")
	if err := json.Unmarshal([]byte(body), &said); err != nil || code != http.StatusOK || said.AnalyticsError != "" || said.SearchError != "" {
		t.Fatalf("the figures: %d %v\n%s", code, err, body)
	}
	if said.Analytics.Days != 7 || said.Analytics.Totals.Users != 120 || said.Analytics.Totals.Engagement != 36 || said.Analytics.Previous.Users != 100 || said.Analytics.Pages[0].Detail != "/" ||
		said.Search.Totals.Clicks != 40 || said.Search.Queries[0].Name != "chess club" || said.At == "" {
		t.Errorf("the figures: %s", body)
	}
	owner.get(googleFiguresPath + "?days=7")
	// an answer is shown in the part of the page it is about
	if code, _, loc := owner.post(googlePath, url.Values{"op": {"search"}}); code != http.StatusSeeOther || !strings.HasSuffix(loc, "&at=search#google-search") {
		t.Fatalf("Search Console's answer goes to its section: %d %s", code, loc)
	} else {
		u, _ := url.Parse(loc)
		_, body, _ := owner.get(googlePath + "?" + u.RawQuery)
		sc := body[strings.Index(body, `id="google-search"`):]
		top := body[:strings.Index(body, `id="google-analytics"`)]
		if !strings.Contains(sc[:600], `class="notice"`) || strings.Contains(top, `<p class="notice">`) {
			t.Errorf("the answer is beside Search Console, not at the top:\n%s", body)
		}
	}
	if n := fake.count("/data/properties/1:batchRunReports"); n != 1 {
		t.Errorf("Google was asked %d times for an answer kept an hour", n)
	}

	// a grant Google no longer honours: said so, the tag untouched
	fake.mu.Lock()
	fake.revoked = true
	fake.mu.Unlock()
	a.setGoogle(ctx, 0, map[string]string{"refresh_token": "the-grant"}) // opened again: no access token held
	_, body, _ = owner.get(googleFiguresPath + "?days=28")
	if !strings.Contains(body, "no longer honours the connection") {
		t.Errorf("a revoked grant: %s", body)
	}

	// disconnecting forgets the grant and leaves the tag
	if code, _, loc := owner.post(googlePath, url.Values{"op": {"disconnect"}}); code != http.StatusSeeOther || !strings.Contains(loc, "Disconnected") {
		t.Fatalf("disconnecting: %d %s", code, loc)
	}
	s = a.googleSettings()
	if s["refresh_token"] != "" || s["account_email"] != "" || s["measurement_id"] != "G-SITE1" || fake.count("/revoke") == 0 {
		t.Errorf("disconnected: %v, revoked %d times", s, fake.count("/revoke"))
	}
	if _, body, _ := visitor.get("/"); !strings.Contains(body, "G-SITE1") {
		t.Error("the tag went with the connection")
	}
	if _, body, _ := owner.get(googleFiguresPath); !strings.Contains(body, "No Google account is connected") {
		t.Errorf("the figures, disconnected: %s", body)
	}
}

// A live app has Stats → Google whether or not its routing names a google
// listener: the handler adds one, its site the app's public address, and the
// page is where it is set up. Where the DNS page does not keep the site's
// domain yet, the page says so and leads there. A staging copy is given no
// listener, and has no page.
func TestGoogleIsEveryLiveApps(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	open := func(staging string, dns bool) (*App, *httptest.Server) {
		dir := servicesFixture(t, true)
		if dns {
			os.WriteFile(filepath.Join(dir, "routing", "dns.yaml"), []byte("listeners:\n  dns: {type: cloudflare}\n"), 0o644)
		}
		a, err := New(context.Background(), Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
			TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
			GoogleClientID: "hosting-client", GoogleClientSecret: "hosting-secret", BaseURL: "https://www.club.org", Staging: staging})
		if err != nil {
			t.Fatal(err)
		}
		srv := serve(t, a)
		t.Cleanup(func() { srv.Close(); a.Close() })
		return a, srv
	}
	a, srv := open("", true)
	if a.googleName != googleDefaultName || a.googlePath != googlePath || a.googleSettings()["site"] != "https://www.club.org" {
		t.Fatalf("the listener a live app is given: %q at %q, %v", a.googleName, a.googlePath, a.googleSettings())
	}
	owner := newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	code, body, _ := owner.get(googlePath)
	if code != http.StatusOK || !strings.Contains(body, `href="/_dd/google/connect"`) ||
		!strings.Contains(body, "DNS is not set up for club.org yet") || !strings.Contains(body, `<a href="/admin/dns">Set up DNS</a>`) {
		t.Fatalf("the Google page of an app not set up: %d\n%s", code, body)
	}
	if method, id, prop := a.googleSearchWant(a.googleSettings()); method != "META" || id != "https://www.club.org/" || prop != id {
		t.Errorf("without the zone the site is verified by its home page: %s %s %s", method, id, prop)
	}

	// no DNS page (an app whose domain is kept elsewhere): nothing to lead to
	a, srv = open("", false)
	owner = newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	if code, body, _ := owner.get(googlePath); code != http.StatusOK || strings.Contains(body, "Set up DNS") {
		t.Errorf("the Google page of an app with no DNS page: %d", code)
	}

	// a staging copy
	a, srv = open("on", true)
	owner = newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	if a.googleName != "" || a.googlePath != "" {
		t.Fatalf("a staging copy has a google listener: %q", a.googleName)
	}
	if code, _, _ := owner.get(googlePath); code != http.StatusNotFound {
		t.Errorf("a staging copy's Google page: %d", code)
	}
}

// An app with no routing of its own (the one database the server
// configures) has no google listener: no Google page, no tag and no way to
// connect.
func TestNoGoogleWithoutTheListener(t *testing.T) {
	a, srv := newTestApp(t)
	owner := newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	if a.googlePath != "" || a.googleName != "" {
		t.Fatalf("a Google page at %q", a.googlePath)
	}
	for _, p := range []string{googlePath, googleConnectPath, googleFiguresPath} {
		if code, _, _ := owner.get(p); code != http.StatusNotFound {
			t.Errorf("%s: %d", p, code)
		}
	}
	if _, body, _ := owner.get(statsServerPath); strings.Contains(body, ">Google<") {
		t.Error("the menu has Google")
	}
	if got := withGoogleTag("default-src 'self'; img-src 'self' data:; script-src 'self' https://pay.example; connect-src 'self' https://pay.example; base-uri 'none'"); got !=
		"default-src 'self'; img-src 'self' data: "+googleDataHosts+"; script-src 'self' https://pay.example "+googleTagHost+"; connect-src 'self' https://pay.example "+googleDataHosts+"; base-uri 'none'" {
		t.Errorf("a policy with a connect-src of its own: %s", got)
	}
}

// Where the DNS page keeps the site's zone, the site is a domain property:
// the proof is a TXT record the server puts in the zone through the zone's
// listener, once, and Google is asked again until it sees it.
func TestGoogleVerifiesByDNS(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	fake := &googleFake{calls: map[string]int{}, unproven: true}
	gs := httptest.NewServer(fake)
	defer gs.Close()
	was, wasClient := google.Service, google.Client
	google.Service = google.Addresses{Token: gs.URL + "/token", Revoke: gs.URL + "/revoke", Admin: gs.URL + "/admin", Data: gs.URL + "/data", API: gs.URL + "/api"}
	google.Client = gs.Client()
	defer func() { google.Service, google.Client = was, wasClient }()
	zone := &fakeZone{recs: map[string]map[string]any{}}
	cf := httptest.NewServer(zone)
	defer cf.Close()

	dir := servicesFixture(t, true)
	os.WriteFile(filepath.Join(dir, "routing", "google.yaml"), []byte("listeners:\n  google: {type: google, site: \"https://www.example.com/\"}\n"+
		"  dns: {type: cloudflare, zone: example.com, api_token: tok, base_url: \""+cf.URL+"\"}\n"), 0o644)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		GoogleClientID: "hosting-client", GoogleClientSecret: "hosting-secret"}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	ctx := context.Background()
	deadline := time.Now().Add(5 * time.Second)
	for turn := 1; a.dnsReached(ctx) == "" && time.Now().Before(deadline); turn++ {
		a.Reg.AskDue(ctx, time.Now().Add(time.Duration(turn)*time.Hour)) // the dns package looks at the zone
		time.Sleep(50 * time.Millisecond)
	}
	if err := a.setGoogle(ctx, 0, map[string]string{"refresh_token": "the-grant"}); err != nil {
		t.Fatal(err)
	}
	if method, id, prop := a.googleSearchWant(a.googleSettings()); method != "DNS_TXT" || id != "example.com" || prop != "sc-domain:example.com" {
		t.Fatalf("how the site is verified: %s %s %s", method, id, prop)
	}
	proofs := func() int {
		zone.mu.Lock()
		defer zone.mu.Unlock()
		n := 0
		for _, r := range zone.recs {
			if r["type"] == "TXT" && r["name"] == "example.com" && strings.Trim(r["content"].(string), `"`) == "google-site-verification=dns-proof" {
				n++
			}
		}
		return n
	}
	// the proof is placed (a record of the dns package's, put in the zone by
	// its route); Google does not see it yet
	st := a.googleVerify(ctx, 0)
	for i := 0; i < 100 && proofs() == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if st.State != "waiting" || st.Method != "DNS_TXT" || !strings.Contains(st.Detail, "could not be found") || proofs() != 1 {
		t.Fatalf("the first try: %+v, %d proofs in the zone", st, proofs())
	}
	if a.googleSettings()["search_property"] != "" {
		t.Error("a site Google has not verified is in Search Console")
	}
	// asked again once it has spread: verified, and the proof not placed twice
	fake.mu.Lock()
	fake.unproven = false
	fake.mu.Unlock()
	if st := a.googleVerify(ctx, 0); st.State != "" || proofs() != 1 {
		t.Fatalf("the second try: %+v, %d proofs in the zone", st, proofs())
	}
	if s := a.googleSettings(); s["search_property"] != "sc-domain:example.com" || s["site_verification"] != "" || fake.count("/api/webmasters/v3/sites/sc-domain:example.com") != 1 {
		t.Errorf("verified: %v", s)
	}
}

// With a relay, Google is given the relay's address, and the state says the
// app's own callback, signed with the relay's key; the code is exchanged
// naming the relay's address too.
func TestGoogleRelay(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	const relay = "https://relay.example/google/callback"
	fake := &googleFake{calls: map[string]int{}, redirect: relay}
	gs := httptest.NewServer(fake)
	defer gs.Close()
	was, wasClient := google.Service, google.Client
	google.Service = google.Addresses{Token: gs.URL + "/token", Revoke: gs.URL + "/revoke", Admin: gs.URL + "/admin", Data: gs.URL + "/data", API: gs.URL + "/api"}
	google.Client = gs.Client()
	defer func() { google.Service, google.Client = was, wasClient }()

	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	os.WriteFile(filepath.Join(dir, "routing", "google.yaml"), []byte("listeners:\n  google: {type: google, site: \"https://club.org/\"}\n"), 0o644)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		GoogleClientID: "hosting-client", GoogleClientSecret: "hosting-secret", GoogleRedirect: relay, GoogleRelayKey: "relay-key"}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	owner := newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")

	_, _, hd := owner.get(googleConnectPath)
	to, _ := url.Parse(hd.Get("Location"))
	q := to.Query()
	if q.Get("redirect_uri") != relay {
		t.Fatalf("Google was given %q, not the relay", q.Get("redirect_uri"))
	}
	if target, ok := RelayTarget("relay-key", q.Get("state")); !ok || target != srv.URL+googleCallbackPath {
		t.Fatalf("the state's address: %q %v", target, ok)
	}
	if _, ok := RelayTarget("another-key", q.Get("state")); ok {
		t.Fatal("a state checked with another key")
	}
	parts := strings.Split(q.Get("state"), ".")
	forged := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte("https://evil.example/")) + "." + parts[2]
	if _, ok := RelayTarget("relay-key", forged); ok {
		t.Fatal("a state with another address passed")
	}
	// the relay sends the browser on with Google's query as it came
	code, _, hd := owner.get(googleCallbackPath + "?code=the-code&state=" + url.QueryEscape(q.Get("state")))
	if code != http.StatusSeeOther || !strings.Contains(hd.Get("Location"), "done=Connected+as+owner%40example.com") {
		t.Fatalf("back from Google through the relay: %d %s", code, hd.Get("Location"))
	}
}

func TestGoogleAt(t *testing.T) {
	for op, want := range map[string]string{"property": "analytics", "create": "analytics", "search": "search", "tag": "", "disconnect": ""} {
		if got := googleAt(op); got != want {
			t.Errorf("%s: %q", op, got)
		}
	}
}
