package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/muktihari/fit/encoder"
	"github.com/muktihari/fit/profile/filedef"
	"github.com/muktihari/fit/profile/mesgdef"
	"github.com/muktihari/fit/profile/typedef"

	"github.com/timeofmind/data-driven-framework-go/layer/layertest"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// The tests run the handler against testdata/walkclub, a small fixture app
// (app.yaml + model + pages + theme). Nothing here knows about any real application.
const fixtureApp = "testdata/walkclub"

func newTestApp(t *testing.T) (*App, *httptest.Server) {
	return newTestAppAt(t, fixtureApp)
}

func newTestAppAt(t *testing.T, dir string) (*App, *httptest.Server) {
	t.Helper()
	cfg := Config{
		AppDir: dir, Driver: "sqlite", DSN: filepath.Join(t.TempDir(), "app.db"),
		Admins:   []string{"admin@example.com"},
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), // every node has one: tokens and secrets need it
	}
	if dsn := os.Getenv("DDF_TEST_MYSQL_DSN"); dsn != "" {
		cfg.Driver, cfg.DSN = "mysql", dsn
		resetMySQL(t, dsn)
	}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	return a, srv
}

// browser is a cookie-keeping client that never follows redirects.
type browser struct {
	t    *testing.T
	base string
	c    *http.Client
}

func newBrowser(t *testing.T, srv *httptest.Server) *browser {
	jar, _ := cookiejar.New(nil)
	return &browser{t: t, base: srv.URL, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (b *browser) get(path string) (int, string, http.Header) {
	b.t.Helper()
	resp, err := b.c.Get(b.base + path)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header
}

var csrfRE = regexp.MustCompile(`(?:name="_csrf" value|name="dd-csrf" content)="([0-9a-f]{64})"`)

func (b *browser) csrf(path string) string {
	b.t.Helper()
	_, body, _ := b.get(path)
	m := csrfRE.FindStringSubmatch(body)
	if m == nil {
		b.t.Fatalf("no CSRF token on %s:\n%s", path, body)
	}
	return m[1]
}

var viewRE = regexp.MustCompile(`name="_view" value="([^"]+)"`)

// post submits form to path. Without _csrf (and _view) it takes them from
// the page at path first: its token, and the view of its first form.
func (b *browser) post(path string, form url.Values) (int, string, string) {
	b.t.Helper()
	if form.Get("_csrf") == "" {
		_, body, _ := b.get(path)
		m := csrfRE.FindStringSubmatch(body)
		if m == nil {
			b.t.Fatalf("no CSRF token on %s:\n%s", path, body)
		}
		form.Set("_csrf", m[1])
		if v := viewRE.FindStringSubmatch(body); v != nil && form.Get("_view") == "" && path != "/signup" && path != "/login" && path != "/logout" {
			form.Set("_view", v[1])
		}
	}
	resp, err := b.c.PostForm(b.base+path, form)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(body), resp.Header.Get("Location")
}

// testApps are the apps the tests serve, by their address: for owner.
var testApps sync.Map

// serve serves a test's app (closed when the test ends).
func serve(t *testing.T, a *App) *httptest.Server {
	srv := httptest.NewServer(a)
	testApps.Store(srv.URL, a)
	t.Cleanup(func() { testApps.Delete(srv.URL) })
	return srv
}

// owner signs an owner in as the builder does: a link that enters, made
// through the records' API as the operator (the node's key), opened — and
// for a login with no account yet, a password set there.
func (b *browser) owner(email, name string) {
	b.t.Helper()
	at := "/admin/enter/" + b.enterKey(email)
	code, _, _ := b.get(at)
	if code == http.StatusSeeOther {
		return // an account already: signed in
	}
	if code != http.StatusOK {
		b.t.Fatalf("owner %s: the link's page: %d", email, code)
	}
	if code, body, _ := b.post(at, url.Values{"_view": {"admin_enter_sign_up"}, "pw": {"long enough pw"}, "pw_confirm": {"long enough pw"}, "name": {name}}); code != http.StatusSeeOther {
		b.t.Fatalf("owner %s: setting the password: %d %s", email, code, extractAlert(body))
	}
}

// enterKey is the key of a link that enters for email, made through the
// records' API as the operator (the node's key).
func (b *browser) enterKey(email string) string {
	b.t.Helper()
	v, ok := testApps.Load(b.base)
	if !ok {
		b.t.Fatalf("owner: no app served at %s (serve it with serve(t, a))", b.base)
	}
	a := v.(*App)
	body := strings.NewReader(`{"login":"` + email + `","enters":true}`)
	var key string
	for try := 0; ; try++ {
		body.Seek(0, io.SeekStart)
		rq, _ := http.NewRequest(http.MethodPost, b.base+"/api/v1/dd-admin-sign-in-links", body)
		rq.Header.Set("Content-Type", "application/json")
		rq.Header.Set("Authorization", "Operator "+a.srv.Signer.Sign(ux.Claims{Operator: true, Exp: time.Now().Add(time.Minute).Unix()}))
		rs, err := http.DefaultClient.Do(rq)
		if err != nil {
			b.t.Fatal(err)
		}
		out, _ := io.ReadAll(rs.Body)
		rs.Body.Close()
		if rs.StatusCode == http.StatusCreated {
			var made struct {
				Key string `json:"key"`
			}
			json.Unmarshal(out, &made)
			key = made.Key
			break
		}
		if rs.StatusCode != http.StatusUnprocessableEntity || try > 50 { // the owners are taken a moment after the start
			b.t.Fatalf("owner %s: the link: %d %s", email, rs.StatusCode, out)
		}
		time.Sleep(100 * time.Millisecond)
	}
	return key
}

// The operator's link, opened again after its login set a password through
// it (the builder signs in once to seed, then again to open the pages),
// signs that account in as any link that enters does, within its time.
func TestEnterLinkOpenedAgain(t *testing.T) {
	_, srv := newTestApp(t)
	b := newBrowser(t, srv)
	key := b.enterKey("admin@example.com")
	at := "/admin/enter/" + key
	if code, _, _ := b.get(at); code != http.StatusOK {
		t.Fatalf("the link's page: %d", code)
	}
	if code, body, _ := b.post(at, url.Values{"_view": {"admin_enter_sign_up"}, "pw": {"long enough pw"}, "pw_confirm": {"long enough pw"}, "name": {"Admin"}}); code != http.StatusSeeOther {
		t.Fatalf("setting the password: %d %s", code, extractAlert(body))
	}
	again := newBrowser(t, srv)
	if code, _, h := again.get(at); code != http.StatusSeeOther || h.Get("Location") != "/admin" {
		t.Fatalf("the link opened again: %d %s", code, h.Get("Location"))
	}
}

func (b *browser) signup(email, name string) string {
	b.t.Helper()
	code, body, loc := b.post("/signup", url.Values{"_view": {"sign_up"}, "email": {email}, "pw": {"long enough pw"}, "pw_confirm": {"long enough pw"}, "name": {name}})
	if code != http.StatusSeeOther {
		b.t.Fatalf("signup %s: %d\n%s", email, code, extractAlert(body))
	}
	return loc
}

func (b *browser) create(path string, form url.Values) string {
	b.t.Helper()
	code, body, loc := b.post(path, form)
	if code != http.StatusSeeOther {
		b.t.Fatalf("create %s: %d %s", path, code, extractAlert(body))
	}
	return loc
}

func (b *browser) upload(files map[string][]byte) string {
	b.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	mw.WriteField("_csrf", b.csrf("/upload"))
	mw.WriteField("_view", "upload1")
	mw.WriteField("_op", "upload")
	for name, data := range files {
		fw, _ := mw.CreateFormFile("files", name)
		fw.Write(data)
	}
	mw.Close()
	resp, err := b.c.Post(b.base+"/upload", mw.FormDataContentType(), &buf)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 {
		b.t.Fatalf("upload: %d %s", resp.StatusCode, extractAlert(string(body)))
	}
	return string(body)
}

func extractAlert(body string) string {
	var out []string
	for _, re := range []*regexp.Regexp{regexp.MustCompile(`<p class="alert">(.*?)</p>`), regexp.MustCompile(`<p class="err">(.*?)</p>`), regexp.MustCompile(`<h1>(.*?)</h1>`)} {
		for _, m := range re.FindAllStringSubmatch(body, -1) {
			out = append(out, m[1])
		}
	}
	return strings.Join(out, " | ")
}

func idOf(loc string) string { return loc[strings.LastIndex(loc, "/")+1:] }

func mustID(loc string) int64 { n, _ := strconv.ParseInt(idOf(loc), 10, 64); return n }

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestAccountsAccessAndForms(t *testing.T) {
	_, srv := newTestApp(t)
	ann := newBrowser(t, srv)
	me := ann.signup("Ann@Example.com", "Ann")
	if !strings.HasPrefix(me, "/c/members/") {
		t.Fatalf("signup redirect %q", me)
	}
	if code, body, _ := ann.get(me); code != 200 || !strings.Contains(body, "Ann") || strings.Contains(body, "ann@example.com") {
		t.Fatalf("profile: %d, hidden login leaked: %v", code, strings.Contains(body, "ann@example.com"))
	}
	other := newBrowser(t, srv)
	// the password is asked twice (confirm: true)
	if code, body, _ := other.post("/signup", url.Values{"_view": {"sign_up"}, "email": {"cy@example.com"}, "pw": {"long enough pw"}, "pw_confirm": {"another pw!"}, "name": {"Cy"}}); code == http.StatusSeeOther || !strings.Contains(body, "doesn&#39;t match the") {
		t.Fatalf("a sign-up whose passwords differ: %d %s", code, extractAlert(body))
	}
	code, body, _ := other.post("/signup", url.Values{"_view": {"sign_up"}, "email": {"ann@example.com"}, "pw": {"long enough pw"}, "pw_confirm": {"long enough pw"}, "name": {"X"}})
	if code != 200 || !strings.Contains(body, "already has an account") {
		t.Fatalf("duplicate signup: %d %s", code, extractAlert(body))
	}

	private := ann.create("/c/routes/new", url.Values{"name": {"Secret loop"}, "distance_km": {"5"}})
	public := ann.create("/c/routes/new", url.Values{"name": {"Harbour walk"}, "distance_km": {"8"}, "visibility": {"public"}})
	anon := newBrowser(t, srv)
	if code, _, _ := anon.get(private); code != 404 {
		t.Errorf("anonymous sees a private row: %d", code)
	}
	if code, _, _ := anon.get(public); code != 200 {
		t.Errorf("anonymous cannot see a public row: %d", code)
	}
	if _, list, _ := anon.get("/c/routes"); strings.Contains(list, "Secret loop") || !strings.Contains(list, "Harbour walk") {
		t.Error("list leaks a private row or misses a public one")
	}

	ben := newBrowser(t, srv)
	ben.signup("ben@example.com", "Ben")
	if code, _, _ := ben.get(private + "/edit"); code != 404 {
		t.Errorf("ben opens ann's private editor: %d", code)
	}
	if code, _, _ := ben.get(public + "/edit"); code != 403 {
		t.Errorf("ben edits ann's public row: %d", code)
	}
	if code, _, _ := ben.post(public, url.Values{"_csrf": {ben.csrf("/c/routes/new")}, "_view": {"detail1"}, "_op": {"delete"}}); code != 403 {
		t.Errorf("ben deletes ann's row: %d", code)
	}
	code, body, _ = ben.post("/c/walks/new", url.Values{"route_id": {idOf(private)}, "day": {"2026-11-05"}, "title": {"x"}})
	if code != 200 || !strings.Contains(body, "does not exist") {
		t.Errorf("linked to a private row: %d %s", code, extractAlert(body))
	}
	code, body, _ = ben.post("/c/walks/new", url.Values{"route_id": {idOf(public)}, "day": {"2026-11-05"}, "title": {"x"}})
	if code != 200 || !strings.Contains(body, "must be one of your own") {
		t.Errorf("linked to someone else's row: %d %s", code, extractAlert(body))
	}
	resp, _ := ben.c.PostForm(srv.URL+"/c/routes/new", url.Values{"name": {"x"}, "_view": {"form1"}})
	if resp.StatusCode != 403 {
		t.Errorf("missing CSRF accepted: %d", resp.StatusCode)
	}

	code, body, _ = ann.post("/c/walks/new", url.Values{"day": {"2026-11-02"}, "title": {"Evening"}, "distance_km": {"-1"}, "duration": {"1:75"}})
	if code != 200 || !strings.Contains(body, "must be at least 0") || !strings.Contains(body, "must be a duration") {
		t.Errorf("validation: %d %s", code, extractAlert(body))
	}
	walk := ann.create("/c/walks/new", url.Values{"day": {"2026-11-02"}, "title": {"Evening"}, "distance_km": {"8"}, "duration": {"1:36:00"}, "route_id": {idOf(public)}})
	if _, wp, _ := ann.get(walk); !strings.Contains(wp, "1:36:00") || !strings.Contains(wp, "12:00 /km") {
		t.Errorf("duration display or computed field missing")
	}
	if _, rp, _ := ann.get(public); !strings.Contains(rp, "2026-11-02") {
		t.Error("trigger did not update the linked route")
	}

	ann.post("/logout", url.Values{"_view": {"sign_out"}, "_csrf": {ann.csrf("/c/routes/new")}})
	if code, _, h := ann.get("/c/routes/new"); code != 303 || !strings.HasPrefix(h.Get("Location"), "/login") {
		t.Errorf("signed-out create should redirect to login: %d", code)
	}
	code, _, loc := ann.post("/login", url.Values{"_view": {"sign_in"}, "email": {"ANN@example.com"}, "pw": {"long enough pw"}, "next": {"/calendar"}})
	if code != 303 || loc != "/calendar" {
		t.Fatalf("login: %d %q", code, loc)
	}
	if code, body, _ := ann.post("/login", url.Values{"_view": {"sign_in"}, "email": {"ann@example.com"}, "pw": {"wrong"}}); code != 200 || !strings.Contains(body, "match an account") {
		t.Errorf("bad password: %d", code)
	}
}

func TestThemeAndManifest(t *testing.T) {
	_, srv := newTestApp(t)
	b := newBrowser(t, srv)
	_, home, _ := b.get("/")
	if !strings.Contains(home, `data-theme="walkclub"`) || !strings.Contains(home, "/static/club.css") {
		t.Error("the app's theme layout was not used")
	}
	if code, css, h := b.get("/static/club.css"); code != 200 || !strings.Contains(css, "serif") || !strings.HasPrefix(h.Get("Content-Type"), "text/css") {
		t.Errorf("theme static file: %d", code)
	}
	if code, _, _ := b.get("/static/../app.yaml"); code == 200 {
		t.Error("static path traversal")
	}
	if _, signup, _ := b.get("/signup"); !strings.Contains(signup, "Join the club.") {
		t.Error("signup intro from app.yaml missing")
	}

	// An app without a theme falls back to the built-in default.
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "model"), 0o755)
	os.MkdirAll(filepath.Join(dir, "pages"), 0o755)
	for _, f := range []string{"club.yaml", "library.yaml", "rules.yaml"} {
		src, _ := os.ReadFile(filepath.Join(fixtureApp, "model", f))
		os.WriteFile(filepath.Join(dir, "model", f), src, 0o644)
	}
	os.WriteFile(filepath.Join(dir, "pages", "home.yaml"), []byte("path: /\ntitle: Bare home\ninterface_views:\n  - {type: text, text: Hello}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "app.yaml"), []byte("name: Bare\n"), 0o644)
	_, srv2 := newTestAppAt(t, dir)
	b2 := newBrowser(t, srv2)
	if _, h, _ := b2.get("/"); !strings.Contains(h, "/static/style.css") || !strings.Contains(h, "Bare") {
		t.Error("default theme not used for an app without one")
	}
	if code, _, _ := b2.get("/static/style.css"); code != 200 {
		t.Error("default stylesheet missing")
	}
	// The component library: its script by its plain name, its stylesheet with the static files.
	if code, js, _ := b2.get("/_dd/components.js"); code != 200 || !strings.Contains(js, "dd.components = components") {
		t.Errorf("components.js: %d", code)
	}
	if code, css, _ := b2.get("/static/components.css"); code != 200 || !strings.Contains(css, "data-dd-radius") {
		t.Errorf("components.css: %d", code)
	}
}

func fitFile(t *testing.T, start time.Time, km float64, secs float64) []byte {
	t.Helper()
	act := filedef.NewActivity()
	act.FileId = *mesgdef.NewFileId(nil).SetType(typedef.FileActivity).SetManufacturer(typedef.ManufacturerCoros).
		SetProductName("PACE 3").SetTimeCreated(start)
	act.Activity = mesgdef.NewActivity(nil).SetTimestamp(start.Add(time.Duration(secs) * time.Second)).SetNumSessions(1)
	half := secs / 2
	for i := 0; i < 2; i++ {
		ls := start.Add(time.Duration(float64(i)*half) * time.Second)
		act.Laps = append(act.Laps, mesgdef.NewLap(nil).SetTimestamp(ls.Add(time.Duration(half)*time.Second)).SetStartTime(ls).
			SetTotalElapsedTimeScaled(half).SetTotalTimerTimeScaled(half).SetTotalDistanceScaled(km*500))
	}
	act.Sessions = append(act.Sessions, mesgdef.NewSession(nil).SetTimestamp(start.Add(time.Duration(secs)*time.Second)).
		SetStartTime(start).SetSport(typedef.SportWalking).SetTotalElapsedTimeScaled(secs).SetTotalTimerTimeScaled(secs).
		SetTotalDistanceScaled(km*1000).SetFirstLapIndex(0).SetNumLaps(2))
	fit := act.ToFIT(nil)
	var buf bytes.Buffer
	if err := encoder.New(&buf).Encode(&fit); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gpxFile(start time.Time, km float64, secs float64) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><gpx creator="test" version="1.1" xmlns="http://www.topografix.com/GPX/1/1"><trk><type>walking</type><trkseg>`)
	n := 60
	for i := 0; i <= n; i++ {
		f := float64(i) / float64(n)
		fmt.Fprintf(&b, `<trkpt lat="%.6f" lon="-123.4"><time>%s</time></trkpt>`, 48.65+km/111.195*f, start.Add(time.Duration(secs*f)*time.Second).Format(time.RFC3339))
	}
	b.WriteString(`</trkseg></trk></gpx>`)
	return []byte(b.String())
}

func TestUploadsDrivenBySchema(t *testing.T) {
	a, srv := newTestApp(t)
	org := newBrowser(t, srv)
	org.signup("org@example.com", "Organiser")
	meetup := org.create("/c/meetups/new", url.Values{"title": {"Sunday stroll"}, "day": {"2026-11-03"}, "open": {"1"}})
	closed := org.create("/c/meetups/new", url.Values{"title": {"Closed one"}, "day": {"2026-11-04"}})

	w := newBrowser(t, srv)
	w.signup("walker@example.com", "Wendy")
	route := w.create("/c/routes/new", url.Values{"name": {"Seafront"}, "distance_km": {"6"}})
	if _, mp, _ := w.get(meetup); !strings.Contains(mp, ">Attend<") {
		t.Fatal("add_label from the schema not shown")
	}
	if _, cp, _ := w.get(closed); strings.Contains(cp, ">Attend<") {
		t.Error("add_when false (closed meetup) still offers Attend")
	}
	w.create("/c/attendances/new?meetup_id="+idOf(meetup), url.Values{"meetup_id": {idOf(meetup)}})
	if _, mp, _ := w.get(meetup); strings.Contains(mp, ">Attend<") {
		t.Error("Attend still offered after attending (unique meetup+member)")
	}

	// 6.02 km in 1:12:00 on Nov 3, Vancouver evening (UTC next day).
	start := time.Date(2026, 11, 4, 1, 30, 0, 0, time.UTC)
	res := w.upload(map[string][]byte{"walk.fit": fitFile(t, start, 6.02, 4320)})
	if !strings.Contains(res, "imported") || !strings.Contains(res, "Seafront") || !strings.Contains(res, "Sunday stroll") {
		t.Fatalf("upload did not import / link / create per the schema:\n%s", res)
	}
	if res := w.upload(map[string][]byte{"again.fit": fitFile(t, start, 6.02, 4320)}); !strings.Contains(res, "already uploaded") {
		t.Error("dedupe failed")
	}
	if res := w.upload(map[string][]byte{"route.tcx": []byte(`<?xml version="1.0"?><TrainingCenterDatabase><Activities><Activity Sport="Walking"><Id>2026-11-03T10:00:00Z</Id><Lap StartTime="2026-11-03T10:00:00Z"><TotalTimeSeconds>60</TotalTimeSeconds><DistanceMeters>100</DistanceMeters></Lap></Activity></Activities></TrainingCenterDatabase>`)}); !strings.Contains(res, "not a supported file") {
		t.Error("a format the class does not import was accepted")
	}

	ctx := context.Background()
	walks, _ := a.Reg.MustClass("Walk").List(ctx, runtime.Query{})
	if len(walks) != 1 {
		t.Fatalf("%d walks", len(walks))
	}
	wk := walks[0]
	if wk.String("day") != "2026-11-03" || wk.String("kind") != "other" || wk.Float("distance_km") != 6.02 || wk.Int("duration") != 4320 {
		t.Errorf("mapped fields: %v", wk.Values)
	}
	if legs, _ := a.Reg.MustClass("Leg").List(ctx, runtime.Query{}); len(legs) != 2 {
		t.Errorf("%d legs", len(legs))
	}
	if r, _ := a.Reg.MustClass("Route").Load(ctx, mustID(route)); r.String("last_walked") != "2026-11-03" {
		t.Error("trigger on the imported record did not run")
	}

	// A faster GPX walk by another attendee on the same day ranks first.
	z := newBrowser(t, srv)
	z.signup("zed@example.com", "Zed")
	z.create("/c/attendances/new?meetup_id="+idOf(meetup), url.Values{"meetup_id": {idOf(meetup)}})
	z.upload(map[string][]byte{"z.gpx": gpxFile(time.Date(2026, 11, 3, 17, 0, 0, 0, time.UTC), 6, 3000)})
	anon := newBrowser(t, srv)
	_, board, _ := anon.get(meetup)
	zi, wi := strings.Index(board, "Zed"), strings.Index(board, "Wendy")
	if !strings.Contains(board, "Best times") || zi < 0 || wi < 0 || zi > wi || !strings.Contains(board, `{"t":"1","cls":"num rank"`) {
		t.Errorf("ranked board wrong (zed %d, wendy %d)", zi, wi)
	}
	if _, legsAnon, _ := anon.get("/api/v1/legs"); !strings.Contains(legsAnon, `"total":0`) {
		t.Errorf("parent-governed rows leaked: %s", legsAnon)
	}
	_, cal, _ := w.get("/calendar?month=2026-11")
	if !strings.Contains(cal, "6 km") {
		t.Error("calendar_label not applied")
	}
	if !strings.Contains(cal, "kind-other") {
		t.Error("enum CSS class missing on calendar items")
	}
}

func TestAPI(t *testing.T) {
	_, srv := newTestApp(t)
	b := newBrowser(t, srv)
	b.signup("api@example.com", "Api")
	resp, err := b.c.Get(srv.URL + "/api/v1/me")
	if err != nil {
		t.Fatal(err)
	}
	var me struct {
		Authenticated bool   `json:"authenticated"`
		CSRF          string `json:"csrf_token"`
		ID            int64  `json:"id"`
	}
	json.NewDecoder(resp.Body).Decode(&me)
	resp.Body.Close()
	do := func(method, path, body, token string) (int, map[string]any) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("X-CSRF-Token", token)
		}
		resp, err := b.c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}
	if code, _ := do("POST", "/api/v1/walks", `{"day":"2026-11-02","title":"Lunch"}`, ""); code != 403 {
		t.Errorf("write without CSRF header: %d", code)
	}
	code, out := do("POST", "/api/v1/walks", `{"day":"2026-11-02","title":"Lunch","distance_km":5,"duration":"50:00","member_id":999,"source_hash":"x"}`, me.CSRF)
	if code != 201 || out["duration"] != float64(3000) || out["source_hash"] != nil {
		t.Fatalf("create: %d %v", code, out)
	}
	if out["pace"] != float64(600) { // a computed value answers too
		t.Errorf("computed pace: %v", out["pace"])
	}
	id := itoa(int64(out["id"].(float64)))
	// slot__contains and slot__in; never on a slot private to its owner.
	do("POST", "/api/v1/walks", `{"day":"2026-11-03","title":"Dinner ride"}`, me.CSRF)
	do("POST", "/api/v1/walks", `{"day":"2026-11-04","title":"Hill"}`, me.CSRF)
	total := func(path string) float64 {
		t.Helper()
		_, out := do("GET", path, "", "")
		n, _ := out["total"].(float64)
		return n
	}
	if n := total("/api/v1/walks?title__contains=inne"); n != 1 {
		t.Errorf("title__contains: %v", n)
	}
	if n := total("/api/v1/walks?title__contains=%25"); n != 3 {
		t.Errorf("a wildcard alone filters nothing: %v", n)
	}
	if n := total("/api/v1/walks?day__in=2026-11-02,2026-11-04"); n != 2 {
		t.Errorf("day__in: %v", n)
	}
	if n := total("/api/v1/walks?title__in=Lunch,Hill"); n != 3 {
		t.Errorf("__in on a slot not filterable by equality filters nothing: %v", n)
	}
	if n, all := total("/api/v1/members?email__contains=nobody-has-this"), total("/api/v1/members"); n != all {
		t.Errorf("email (read: owner) filtered: %v of %v", n, all)
	}
	if code, out := do("PATCH", "/api/v1/walks/"+id, `{"distance_km":-3}`, me.CSRF); code != 422 || failureFields(out) == nil || len(out) != 1 {
		t.Errorf("validation: %d %v", code, out)
	}
	if code, _ := do("DELETE", "/api/v1/walks/"+id, ``, me.CSRF); code != 204 {
		t.Errorf("delete: %d", code)
	}
	// Changing the password takes the current one.
	acct := "/api/v1/members/" + itoa(me.ID)
	if code, out := do("PATCH", acct, `{"pw":"another long pw"}`, me.CSRF); code != 422 || failureFields(out) == nil {
		t.Errorf("password change without the current one: %d %v", code, out)
	}
	if code, out := do("PATCH", acct, `{"pw":"another long pw","current_password":"long enough pw"}`, me.CSRF); code != 200 {
		t.Errorf("password change: %d %v", code, out)
	}
	if code, _ := do("PATCH", acct, `{"name":"Api 2"}`, me.CSRF); code != 200 {
		t.Errorf("other changes need no password: %d", code)
	}
	resp, _ = http.Get(srv.URL + "/api/v1/openapi.json")
	var spec map[string]any
	json.NewDecoder(resp.Body).Decode(&spec)
	resp.Body.Close()
	if spec["info"].(map[string]any)["title"] != "Walk Club" {
		t.Error("openapi title should come from app.yaml")
	}
}

func TestDeleteAccountCascades(t *testing.T) {
	a, srv := newTestApp(t)
	b := newBrowser(t, srv)
	me := b.signup("gone@example.com", "Gone")
	b.create("/c/routes/new", url.Values{"name": {"x"}})
	if _, body, _ := b.get(me + "?_view=detail1&_op=delete"); !strings.Contains(body, "Delete your account?") {
		t.Fatal("no account-deletion confirmation")
	}
	if code, _, _ := b.post(me, url.Values{"_csrf": {b.csrf("/c/routes/new")}, "_view": {"detail1"}, "_op": {"delete"}}); code != 303 {
		t.Fatalf("delete account: %d", code)
	}
	if n, _ := a.Reg.MustClass("Route").Count(context.Background(), runtime.Query{}); n != 0 {
		t.Errorf("rows left after account deletion: %d", n)
	}
}

func TestPassThroughUnknownPaths(t *testing.T) {
	a, _ := newTestApp(t)
	if a.Handle(httptest.NewRecorder(), httptest.NewRequest("GET", "/robots.txt", nil)) {
		t.Error("app claimed /robots.txt")
	}
}

// resetMySQL drops every table in the scratch database named by dsn.
func resetMySQL(t *testing.T, dsn string) {
	t.Helper()
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS = 0")
	rows, err := conn.QueryContext(ctx, "SELECT TABLE_NAME FROM INFORMATION_SCHEMA.TABLES WHERE TABLE_SCHEMA = DATABASE()")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		rows.Scan(&n)
		names = append(names, n)
	}
	rows.Close()
	for _, n := range names {
		if _, err := conn.ExecContext(ctx, "DROP TABLE `"+n+"`"); err != nil {
			t.Fatal(err)
		}
	}
}

// endpointOf is the endpoint behind a listener of the app's routing, for a
// test to put its stand-in for the outside service in (a mailer's Send, a
// language model's Call, an HTTP client pointed at httptest). The app itself
// never reaches for one: it only asks (Registry.Ask) and pushes.
func endpointOf[T any](t *testing.T, a *App, name string) T {
	t.Helper()
	ep, ok := layertest.EndpointOf(a.Reg.Layer(), name)
	if !ok {
		t.Fatalf("listener %s is not a destination that is open", name)
	}
	d, ok := ep.(T)
	if !ok {
		t.Fatalf("listener %s is a %T", name, ep)
	}
	return d
}

// failureFields are the fields of an answer's failure: {"error": {…, "fields": {…}}},
// the one form an error is answered in.
func failureFields(out map[string]any) any {
	e, _ := out["error"].(map[string]any)
	return e["fields"]
}

// The framework's look vocabulary is served as data, beside the directory
// of listeners: the styles each type of view takes, what an arrangement holds.
func TestLookVocabulary(t *testing.T) {
	_, srv := newTestApp(t)
	resp, err := http.Get(srv.URL + "/api/v1/_look")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Data struct {
			ViewTypes []struct {
				Type   string
				Styles []struct{ Name string }
			} `json:"view_types"`
			Components []struct {
				Name   string
				Styles []struct{ Name string }
			}
			Items []struct{ Kind string }
		}
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != 200 {
		t.Fatalf("%d %v", resp.StatusCode, err)
	}
	styles := map[string]bool{}
	for _, v := range out.Data.ViewTypes {
		for _, s := range v.Styles {
			styles[v.Type+"/"+s.Name] = true
		}
	}
	for _, c := range out.Data.Components {
		for _, s := range c.Styles {
			styles[c.Name+"/"+s.Name] = true
		}
	}
	if !styles["text/hero"] || !styles["thread/tail"] || !styles["cards/tiles"] || len(out.Data.Items) == 0 {
		t.Fatalf("the vocabulary: %v, %d items", styles, len(out.Data.Items))
	}
}

// authOf is the app's accounts' class.
func authOf(t *testing.T, a *App) *runtime.Handle {
	t.Helper()
	h, err := a.Reg.AuthClass()
	if err != nil {
		t.Fatal(err)
	}
	return h
}
