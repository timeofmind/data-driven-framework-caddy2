package app

import (
	"context"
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
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	return a, srv
}

// An admin link signs the first admin in: with sign-up off, it leads to a
// sign-up with the login fixed; once the account exists it signs in
// straight away. A link under another key, or for a login that is not an
// admin, is refused.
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
	link := AdminLink(key, "Admin@Example.com", srv.URL, 0)
	if !strings.HasPrefix(link, srv.URL+"/_dd/admin?token=") {
		t.Fatalf("link %s", link)
	}
	path := strings.TrimPrefix(link, srv.URL)
	code, _, h := b.get(path)
	if code != http.StatusSeeOther || !strings.HasPrefix(h.Get("Location"), "/signup?") {
		t.Fatalf("a first admin goes to sign-up: %d %s", code, h.Get("Location"))
	}
	signupURL := h.Get("Location")
	q, _ := url.ParseQuery(strings.TrimPrefix(signupURL, "/signup?"))
	if q.Get("email") != "admin@example.com" || q.Get("_admin") == "" || q.Get("next") != "/admin/services" {
		t.Fatalf("sign-up query %v", q)
	}
	code, body, _ := b.get(signupURL)
	if code != http.StatusOK || !strings.Contains(body, `name="_admin"`) || !strings.Contains(body, `value="admin@example.com"`) {
		t.Fatalf("the sign-up form: %d\n%s", code, body)
	}
	csrf := csrfRE.FindStringSubmatch(body)
	if csrf == nil {
		t.Fatal("no csrf")
	}
	// The form's login is ignored: the link's is used.
	code, body, loc := b.post("/signup", url.Values{"_csrf": {csrf[1]}, "_admin": {q.Get("_admin")}, "next": {"/admin/services"},
		"email": {"someone-else@example.com"}, "pw": {"long enough pw"}, "password_confirm": {"long enough pw"}, "name": {"First Admin"}})
	if code != http.StatusSeeOther || loc != "/admin/services" {
		t.Fatalf("admin sign-up: %d %s\n%s", code, loc, extractAlert(body))
	}
	if code, body, _ := b.get("/admin/services"); code != http.StatusOK || !strings.Contains(body, "Service Configuration") {
		t.Fatalf("the admin backend: %d\n%s", code, body)
	}
	// A second opening signs the account in.
	b2 := newBrowser(t, srv)
	if code, _, h := b2.get(path); code != http.StatusSeeOther || h.Get("Location") != "/admin/services" {
		t.Fatalf("an existing admin is signed in: %d %s", code, h.Get("Location"))
	}
	if code, _, _ := b2.get("/admin/services"); code != http.StatusOK {
		t.Fatalf("signed in by the link: %d", code)
	}
	// The link may say where to land: a path of this app, nothing else.
	for next, want := range map[string]string{"/admin/admins?x=1": "/admin/admins?x=1", "https://evil.example/": "/admin/services", "//evil.example": "/admin/services"} {
		if code, _, h := newBrowser(t, srv).get(path + "&next=" + url.QueryEscape(next)); code != http.StatusSeeOther || h.Get("Location") != want {
			t.Errorf("next=%s: %d %s, want %s", next, code, h.Get("Location"), want)
		}
	}
	// Refused: another key, a login that is not an admin, no token.
	b3 := newBrowser(t, srv)
	if code, _, _ := b3.get(strings.TrimPrefix(AdminLink([]byte("other"), "admin@example.com", srv.URL, 0), srv.URL)); code != http.StatusForbidden {
		t.Fatalf("another key: %d", code)
	}
	if code, _, _ := b3.get(strings.TrimPrefix(AdminLink(key, "bob@example.com", srv.URL, 0), srv.URL)); code != http.StatusForbidden {
		t.Fatalf("not an admin: %d", code)
	}
	if code, _, _ := b3.get("/_dd/admin"); code != http.StatusForbidden {
		t.Fatalf("no token: %d", code)
	}
	if code, _, _ := b3.get("/signup?_admin=nonsense"); code != http.StatusNotFound {
		t.Fatalf("a bad token does not open sign-up: %d", code)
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
	srv := httptest.NewServer(a)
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
	b.signup("admin@example.com", "Admin")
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
