package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/host"
	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// servicesFixture is the walkclub app routed to a bucket whose keys the
// routing file does not give: the app must start all the same, and the
// keys come from the Service Configuration page.
func servicesFixture(t *testing.T, signup bool) string {
	t.Helper()
	dir := t.TempDir()
	if err := copyDir(fixtureApp, dir); err != nil {
		t.Fatal(err)
	}
	if !signup {
		b, _ := os.ReadFile(filepath.Join(dir, "app.yaml"))
		s := strings.Replace(string(b), "signup: {enabled: true,", "signup: {enabled: false,", 1)
		os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(s), 0o644)
	}
	os.MkdirAll(filepath.Join(dir, "routing"), 0o755)
	os.WriteFile(filepath.Join(dir, "routing", "walkclub.yaml"), []byte(fmt.Sprintf(`
listeners:
  db:     {type: sqlite, dsn: %q}
  copies: {type: s3, bucket: club-copies, give_up_after: 1h}
  coach:  {type: llm, providers: claude, claude_model: claude-haiku-5-5, max_tokens: 50, templates: llm}
  pay:    {type: payment, brand_name: "Walk Club", currency: CAD, templates: pay}
routes:
  default: {source: db, flows_to: [db]}
  Route: {source: db, flows_to: [db, copies]}
`, filepath.Join(dir, "club.db"))), 0o644)
	// What a payment's route hands the payment listener: one template per step.
	os.MkdirAll(filepath.Join(dir, "pay"), 0o755)
	for name, src := range payTemplates {
		os.WriteFile(filepath.Join(dir, "pay", name+".yaml"), []byte(src), 0o644)
	}
	return dir
}

// payTemplates make a payment record's message to the payment listener, by
// what the route asks of it and naming the provider the payment holds (the
// framework has no payment code: a payment is a record routed to the
// listener, as shop_payment_test.go there).
var payTemplates = map[string]string{
	"start": `
action: start
provider: "{{.record.provider}}"
amount_cents: "{{.record.amount_cents}}"
currency: "{{.record.currency}}"
description: "{{.record.description}}"
reference: "{{.class}}-{{.record.id}}"
return_url: "{{.base_url}}/_dd/pay/payments/{{.record.id}}/return"
cancel_url: "{{.base_url}}/_dd/pay/payments/{{.record.id}}/cancel"
`,
	"capture": `
action: capture
provider: "{{.record.provider}}"
provider_order_id: "{{.record.provider_order_id}}"
approval_token: "{{.record.approval_token}}"
amount_cents: "{{.record.amount_cents}}"
currency: "{{.record.currency}}"
reference: "{{.class}}-{{.record.id}}"
`,
	"refund": `
action: refund
provider: "{{.record.provider}}"
capture_id: "{{.record.capture_id}}"
amount_cents: "{{if .record.refund_cents}}{{.record.refund_cents}}{{else}}{{.record.amount_cents}}{{end}}"
currency: "{{.record.currency}}"
reference: "{{.class}}-{{.record.id}}"
`,
}

// payRoute is a payment class's route to the payment listener: started
// while new, captured once approved, refunded when a refund is asked for.
func payRoute(class string, listeners ...string) string {
	out := "  " + class + ":\n    source: db\n    flows_to:\n      - db\n"
	for _, l := range listeners {
		out += fmt.Sprintf(`      - {listener: %[1]s, on: [create, update], when: "status == 'new'", template: start}
      - {listener: %[1]s, on: [update], when: "status == 'approved'", template: capture}
      - {listener: %[1]s, on: [update], when: "status == 'refund'", template: refund}
`, l)
	}
	return out
}

func newServicesApp(t *testing.T, dir string, key []byte, admins ...string) (*App, *httptest.Server) {
	t.Helper()
	if admins == nil {
		admins = []string{"admin@example.com"}
	}
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: admins,
		TokenKey: key, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	return a, srv
}

// The operator's link (the builder's): asked of the app with the node's key,
// a link that enters — with sign-up off, the first admin sets a password
// there; once the account exists it signs in straight away. Another key, or
// a login that is not an admin's, is refused. An admin's own link, made on
// the Admins page, asks the password, or the first time lets them set one;
// the public sign-in page refuses an admin.
func TestAdminLink(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, false)
	key := []byte("the-token-key")
	_, srv := newServicesApp(t, dir, key)
	b := newBrowser(t, srv)
	if code, _, _ := b.get("/signup"); code != http.StatusNotFound {
		t.Fatalf("sign-up is off: %d", code)
	}
	ctx := context.Background()
	link, err := host.EnterLink(ctx, srv.URL, "", key, "Admin@Example.com")
	if err != nil || !strings.HasPrefix(link, srv.URL+"/admin/enter/") {
		t.Fatalf("link %s %v", link, err)
	}
	path := strings.TrimPrefix(link, srv.URL)
	code, body, _ := b.get(path)
	if code != http.StatusOK || !strings.Contains(body, `name="pw_confirm"`) || strings.Contains(body, `name="email"`) {
		t.Fatalf("a first admin sets a password, the login fixed: %d\n%s", code, body)
	}
	if code, body, loc := b.post(path, url.Values{"_view": {"admin_enter_sign_up"}, "email": {"someone-else@example.com"}, "pw": {"long enough pw"}, "pw_confirm": {"long enough pw"}, "name": {"First Admin"}}); code != http.StatusSeeOther || loc != "/admin" {
		t.Fatalf("admin sign-up: %d %s\n%s", code, loc, extractAlert(body))
	}
	if code, body, _ := b.get("/admin/services"); code != http.StatusOK || !strings.Contains(body, "Service Configuration") {
		t.Fatalf("the admin backend: %d\n%s", code, body)
	}
	// Another link signs the account in as it is opened.
	link, err = host.EnterLink(ctx, srv.URL, "", key, "admin@example.com")
	if err != nil {
		t.Fatal(err)
	}
	b2 := newBrowser(t, srv)
	if code, _, h := b2.get(strings.TrimPrefix(link, srv.URL)); code != http.StatusSeeOther || h.Get("Location") != "/admin" {
		t.Fatalf("an existing admin is signed in: %d %s", code, h.Get("Location"))
	}
	if code, _, _ := b2.get("/admin/services"); code != http.StatusOK {
		t.Fatalf("signed in by the link: %d", code)
	}
	// The link may say where to land: a path of this app, nothing else.
	for next, want := range map[string]string{"/admin/admins?x=1": "/admin/admins?x=1", "https://evil.example/": "/admin", "//evil.example": "/admin"} {
		if code, _, h := newBrowser(t, srv).get(strings.TrimPrefix(link, srv.URL) + "?next=" + url.QueryEscape(next)); code != http.StatusSeeOther || h.Get("Location") != want {
			t.Errorf("next=%s: %d %s, want %s", next, code, h.Get("Location"), want)
		}
	}
	if _, _, h := newBrowser(t, srv).get(strings.TrimPrefix(link, srv.URL) + "?next=" + url.QueryEscape(`/\evil.example`)); strings.Contains(h.Get("Location"), "evil") {
		t.Errorf("next=/\\evil.example: sent to %s", h.Get("Location"))
	}
	// Refused: another key; a login that is not an admin's; a key that is no link.
	if _, err := host.EnterLink(ctx, srv.URL, "", []byte("other"), "admin@example.com"); err == nil || !strings.Contains(err.Error(), "401") {
		t.Fatalf("another key: %v", err)
	}
	rq, _ := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/"+host.AdminLinksResource, strings.NewReader(`{"login":"bob@example.com","enters":true}`))
	rq.Header.Set("Content-Type", "application/json")
	rq.Header.Set("Authorization", "Operator "+host.OperatorToken(key, time.Minute))
	if rs, err := http.DefaultClient.Do(rq); err != nil || rs.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("not an admin: %v %v", rs, err)
	}
	if code, _, _ := newBrowser(t, srv).get("/admin/enter/1.nonsense.x"); code != http.StatusNotFound {
		t.Fatalf("no link: %d", code)
	}
	// An admin's own link: made on the Admins page; a password set the first
	// time, asked after.
	if code, body, _ := b.post("/admin/admins", url.Values{"_view": {"admins_add"}, "login": {"bea@example.com"}, "level": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("adding bea: %d %s", code, extractAlert(body))
	}
	if code, body, _ := b.post("/admin/admins", url.Values{"_view": {"admin_links_add"}, "login": {"bea@example.com"}, "days": {"30"}}); code != http.StatusSeeOther {
		t.Fatalf("bea's link: %d %s", code, extractAlert(body))
	}
	_, list, _ := b.get("/api/v1/" + host.AdminLinksResource)
	var links struct {
		Data []struct {
			Login, Key string
			Enters     any
		}
	}
	json.Unmarshal([]byte(list), &links)
	own := ""
	for _, l := range links.Data {
		if l.Login == "bea@example.com" {
			own = "/admin/link/" + l.Key
		}
	}
	if own == "" {
		t.Fatalf("bea's link's key: %s", list)
	}
	bea := newBrowser(t, srv)
	if code, body, loc := bea.post(own, url.Values{"_view": {"admin_sign_up"}, "pw": {"bea's password"}, "pw_confirm": {"bea's password"}, "name": {"Bea"}}); code != http.StatusSeeOther || loc != "/admin" {
		t.Fatalf("bea sets her password: %d %s %s", code, loc, extractAlert(body))
	}
	if code, _, _ := bea.get("/admin/stats/server"); code != http.StatusOK {
		t.Fatalf("bea, joined, at the server's figures: %d", code)
	}
	again := newBrowser(t, srv)
	if code, body, _ := again.get(own); code != http.StatusOK || !strings.Contains(body, `name="pw"`) || strings.Contains(body, `name="pw_confirm"`) {
		t.Fatalf("bea's link asks her password: %d", code)
	}
	if code, body, _ := again.post(own, url.Values{"_view": {"admin_sign_in"}, "pw": {"wrong"}}); code == http.StatusSeeOther || !strings.Contains(body, "not this account") {
		t.Fatalf("a wrong password: %d", code)
	}
	if code, _, loc := again.post(own, url.Values{"_view": {"admin_sign_in"}, "pw": {"bea's password"}}); code != http.StatusSeeOther || loc != "/admin" {
		t.Fatalf("bea signs in through her link: %d %s", code, loc)
	}
	if code, _, _ := newBrowser(t, srv).post("/login", url.Values{"_view": {"sign_in"}, "email": {"bea@example.com"}, "pw": {"bea's password"}}); code != http.StatusForbidden {
		t.Fatalf("an admin at the public sign-in page: %d", code)
	}
}

// An app shown in another site's frame (framed_by): its pages let those
// origins frame them, and its cookies are ones a browser sends a frame.
func TestFramedBy(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), FramedBy: []string{"https://*.builder.example", "https://builder.example"},
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	res, err := http.Get(srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if got := res.Header.Get("Content-Security-Policy"); !strings.Contains(got, "frame-ancestors https://*.builder.example https://builder.example;") {
		t.Errorf("policy: %s", got)
	}
	if got := res.Header.Get("X-Frame-Options"); got != "" {
		t.Errorf("X-Frame-Options: %s", got)
	}
	if !strings.Contains(string(body), "/_dd/frame.") {
		t.Error("the page lacks frame.js")
	}
	var csrf string
	for _, c := range res.Header.Values("Set-Cookie") {
		if strings.HasPrefix(c, csrfCookie+"=") {
			csrf = c
		}
	}
	for _, want := range []string{"SameSite=None", "Secure", "Partitioned"} {
		if !strings.Contains(csrf, want) {
			t.Errorf("the CSRF cookie lacks %s: %s", want, csrf)
		}
	}
}

// Service Configuration is the admin package's page: the app's services
// listed, a service's settings each given on its own page — a secret kept
// sealed, never shown — and the listener open with it at once, and again at
// the next start under the same key; under another, it waits.
func TestServiceConfiguration(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	ctx := context.Background()
	if err := a.Reg.Unconfigured("copies"); err == nil || !strings.Contains(err.Error(), "access_key and secret_key are required") {
		t.Fatalf("copies should wait for its keys: %v", err)
	}
	a.Reg.AskDue(ctx, time.Now().Add(time.Hour))
	b := newBrowser(t, srv)
	b.owner("admin@example.com", "Admin")
	var code int
	var body string
	for i := 0; i < 100; i++ {
		if code, body, _ = b.get("/admin/services"); strings.Contains(body, "/admin/services/copies") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if code != http.StatusOK || !strings.Contains(body, "access_key and secret_key are required") {
		t.Fatalf("the services: %d\n%s", code, body)
	}
	row := func(setting string) *runtime.Record {
		t.Helper()
		var recs []*runtime.Record
		var err error
		for i := 0; i < 100; i++ { // the settings are taken after the services
			if recs, err = a.Reg.MustClass("DdServiceSetting").List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", "copies"), runtime.Eq("setting", setting)}}); len(recs) == 1 {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if err != nil || len(recs) != 1 {
			t.Fatalf("the row of %s: %v %v", setting, recs, err)
		}
		return recs[0]
	}
	if code, body, _ = b.get("/admin/services/copies"); code != http.StatusOK || !strings.Contains(body, "secret_key") {
		t.Fatalf("the service's page: %d\n%s", code, body)
	}
	give := func(setting, view, field, value string) {
		t.Helper()
		at := fmt.Sprintf("/admin/services/setting/%d", row(setting).ID())
		if code, body, _ := b.post(at, url.Values{"_view": {view}, field: {value}}); code != http.StatusSeeOther {
			t.Fatalf("give %s: %d\n%s", setting, code, extractAlert(body))
		}
	}
	give("access_key", "setting_give_secret", "secret_value", "AKIAEXAMPLE")
	give("secret_key", "setting_give_secret", "secret_value", "very-secret-value")
	give("region", "setting_give", "value", "us-west-2")
	for i := 0; i < 250 && (a.Reg.Unconfigured("copies") != nil || a.Reg.Settings("copies")["region"] == ""); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if err := a.Reg.Unconfigured("copies"); err != nil {
		t.Fatalf("configured after the saves: %v", err)
	}
	if s := a.Reg.Settings("copies"); s["secret_key"] != "very-secret-value" || s["region"] != "us-west-2" || s["bucket"] != "club-copies" {
		t.Fatalf("opened with %v", s)
	}
	if r := row("secret_key"); !strings.HasPrefix(r.String("secret_value"), "sealed:v1:") || r.Values["value"] != nil {
		t.Errorf("the secret, as kept: %v", r.Values)
	}
	if _, body, _ := b.get(fmt.Sprintf("/admin/services/setting/%d", row("secret_key").ID())); strings.Contains(body, "very-secret") {
		t.Fatal("a secret is never shown again")
	}
	// not for members
	m := newBrowser(t, srv)
	m.signup("bob@example.com", "Bob")
	if code, _, _ := m.get("/admin/services"); code == http.StatusOK {
		t.Fatalf("a member: %d", code)
	}
	srv.Close()
	a.Close()

	a2, srv2 := newServicesApp(t, dir, key)
	if err := a2.Reg.Unconfigured("copies"); err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	srv2.Close()
	a2.Close()
	a3, _ := newServicesApp(t, dir, []byte("a different key"))
	if a3.Reg.Unconfigured("copies") == nil {
		t.Fatal("another token key cannot open the sealed secrets")
	}
}

// An app's settings as the handler kept them before the admin package — a
// secret sealed by it into value, a service set up under _services — are
// moved as a node starts: the secret into secret_value, the service to its
// row of setting type; the listener opens with the secret.
func TestStoredSecretsMoved(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	ctx := context.Background()
	for setting, v := range map[string]string{"access_key": "AKIAEXAMPLE", "secret_key": "very-secret-value"} {
		sealed, err := seal(key, v)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.Reg.ExecSQL(ctx, "INSERT INTO dd_service_settings (listener, setting, value, secret) VALUES (?, ?, ?, 1)", "copies", setting, sealed); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := a.Reg.ExecSQL(ctx, "INSERT INTO dd_service_settings (listener, setting, value, secret) VALUES ('_services', 'news', 'smtp', 0)"); err != nil {
		t.Fatal(err)
	}
	srv.Close()
	a.Close()
	a2, _ := newServicesApp(t, dir, key)
	if err := a2.Reg.Unconfigured("copies"); err != nil && strings.Contains(err.Error(), "secret_key") {
		t.Fatalf("the moved secrets do not open: %v", err)
	}
	if s := a2.Reg.Settings("copies"); s["secret_key"] != "very-secret-value" {
		t.Fatalf("opened with %v", s)
	}
	if got := a2.Reg.RowServices(ctx); got["news"] != "smtp" {
		t.Errorf("the service set up: %v", got)
	}
	recs, _ := a2.Reg.MustClass("DdServiceSetting").ListSource(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", "_services")}})
	if len(recs) != 0 {
		t.Errorf("the old row of the service set up is there still")
	}
}
