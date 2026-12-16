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

// A destination without its keys waits for them; an admin supplies them on
// the page, secrets are kept sealed and never shown again, the destination
// opens with them at once and again at the next start.
func TestServiceConfiguration(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	if err := a.Reg.Unconfigured("copies"); err == nil || !strings.Contains(err.Error(), "access_key and secret_key are required") {
		t.Fatalf("copies should wait for its keys: %v", err)
	}

	b := newBrowser(t, srv)
	if code, _, h := b.get("/admin/services"); code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "/login") {
		t.Fatalf("a visitor is sent to sign in: %d %s", code, h.Get("Location"))
	}
	b.signup("admin@example.com", "Admin")
	code, body, _ := b.get("/admin/services")
	if code != http.StatusOK {
		t.Fatalf("admin page: %d\n%s", code, body)
	}
	for _, want := range []string{"Not configured", "access_key and secret_key are required", `name="s_access_key"`, `name="s_secret_key"`, `name="s_region"`, "<dt>bucket</dt><dd>club-copies</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `name="s_bucket"`) {
		t.Error("a setting the routing file gives is not a field")
	}
	// A per-provider setting is offered for each provider the routing names.
	if !strings.Contains(body, `name="s_claude_api_key"`) || strings.Contains(body, "&lt;p&gt;") || strings.Contains(body, `name="s_claude_model"`) {
		t.Errorf("the llm listener's settings are expanded by provider:\n%s", body)
	}
	if err := a.Reg.Unconfigured("coach"); err == nil || !strings.Contains(err.Error(), "claude_api_key is required") {
		t.Fatalf("coach waits for its key: %v", err)
	}
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"coach"}, "s_claude_api_key": {"sk-test"}}); code != http.StatusSeeOther {
		t.Fatalf("save coach: %d\n%s", code, extractAlert(body))
	}
	if err := a.Reg.Unconfigured("coach"); err != nil {
		t.Fatalf("coach configured: %v", err)
	}

	code, body, loc := b.post("/admin/services", url.Values{"listener": {"copies"}, "s_access_key": {"AKIAEXAMPLE"}, "s_secret_key": {"very-secret-value"}, "s_region": {"us-west-2"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", code, extractAlert(body))
	}
	if a.Reg.Unconfigured("copies") != nil {
		t.Fatalf("configured after the save: %v", a.Reg.Unconfigured("copies"))
	}
	code, body, _ = b.get(loc)
	if code != http.StatusOK || !strings.Contains(body, "Saved copies: configured and running.") || !strings.Contains(body, "Configured and running.") {
		t.Fatalf("after the save: %d\n%s", code, body)
	}
	if strings.Contains(body, "very-secret-value") || strings.Contains(body, "AKIAEXAMPLE") {
		t.Fatal("a secret is never shown again")
	}
	if !strings.Contains(body, `value="us-west-2"`) || !strings.Contains(body, `name="clear_secret_key"`) || !strings.Contains(body, "Stored. Leave blank to keep it.") {
		t.Fatalf("a plain setting is shown, a stored secret offered to forget:\n%s", body)
	}
	// Sealed in the database.
	recs, err := a.Reg.MustClass("FrameworkServiceSetting").List(context.Background(), runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", "copies")}, Limit: 10})
	if err != nil || len(recs) != 3 {
		t.Fatalf("stored: %d %v", len(recs), err)
	}
	for _, r := range recs {
		v := r.String("value")
		switch r.String("setting") {
		case "secret_key", "access_key":
			if !strings.HasPrefix(v, "sealed:v1:") || strings.Contains(v, "very-secret") {
				t.Errorf("%s stored as %q", r.String("setting"), v)
			}
		case "region":
			if v != "us-west-2" {
				t.Errorf("region stored as %q", v)
			}
		}
	}
	// Blank secrets keep what is stored; a changed plain setting takes.
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"copies"}, "s_region": {"eu-west-1"}}); code != http.StatusSeeOther {
		t.Fatalf("second save: %d\n%s", code, extractAlert(body))
	}
	if s := a.Reg.Settings("copies"); s["region"] != "eu-west-1" || s["secret_key"] != "very-secret-value" || s["bucket"] != "club-copies" {
		t.Fatalf("settings after the second save: %v", s)
	}
	// Forgetting the secret leaves the destination waiting again.
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"copies"}, "s_region": {"eu-west-1"}, "clear_secret_key": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("forget: %d\n%s", code, extractAlert(body))
	}
	if a.Reg.Unconfigured("copies") == nil {
		t.Fatal("without its secret key the destination waits again")
	}
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"copies"}, "s_region": {"eu-west-1"}, "s_secret_key": {"another-secret"}}); code != http.StatusSeeOther {
		t.Fatalf("restore: %d\n%s", code, extractAlert(body))
	}
	if a.Reg.Unconfigured("copies") != nil {
		t.Fatal("configured once more")
	}
	// Not for members.
	m := newBrowser(t, srv)
	m.signup("bob@example.com", "Bob")
	if code, _, _ := m.get("/admin/services"); code != http.StatusForbidden {
		t.Fatalf("a member: %d", code)
	}
	if code, _, _ := m.post("/admin/services", url.Values{"_csrf": {m.csrf("/login")}, "listener": {"copies"}, "s_region": {"x"}}); code != http.StatusForbidden {
		t.Fatalf("a member's save: %d", code)
	}
	srv.Close()
	a.Close()

	// The next start opens the destination with what is stored — under the
	// same key; under another key the secrets do not open and it waits.
	a2, srv2 := newServicesApp(t, dir, key)
	if err := a2.Reg.Unconfigured("copies"); err != nil {
		t.Fatalf("after a restart: %v", err)
	}
	if s := a2.Reg.Settings("copies"); s["secret_key"] != "another-secret" || s["region"] != "eu-west-1" {
		t.Fatalf("settings after a restart: %v", s)
	}
	srv2.Close()
	a2.Close()
	a3, _ := newServicesApp(t, dir, []byte("a different key"))
	if a3.Reg.Unconfigured("copies") == nil {
		t.Fatal("another token key cannot open the sealed secrets")
	}
}

// Without a token key the server cannot keep a secret, and says so.
func TestServiceConfigurationNeedsKey(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	_, srv := newServicesApp(t, dir, nil)
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	if _, body, _ := b.get("/admin/services"); !strings.Contains(body, "no <code>token_key_file</code>") {
		t.Fatalf("the page should say secrets cannot be kept:\n%s", body)
	}
	code, body, _ := b.post("/admin/services", url.Values{"listener": {"copies"}, "s_access_key": {"AKIAEXAMPLE"}, "s_secret_key": {"shh"}})
	if code != http.StatusOK || !strings.Contains(body, "cannot be kept") {
		t.Fatalf("saving a secret without a key: %d\n%s", code, extractAlert(body))
	}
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

// A listener working through providers the routing file leaves open (a
// language model's) is a card per kind: the admin ticks the ones in use,
// orders them, and gives each its own keys; the providers setting is derived
// from the cards. A ticked provider without its keys leaves it waiting.
func TestServiceConfigurationProviders(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.WriteFile(filepath.Join(dir, "routing", "tutor.yaml"), []byte(`
listeners:
  tutor: {type: llm, cut_off: fail}
`), 0o644)
	a, srv := newServicesApp(t, dir, []byte("a-token-key-shared-by-the-nodes"))
	if err := a.Reg.Unconfigured("tutor"); err == nil {
		t.Fatal("a language model with no provider waits for one")
	}
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	code, body, _ := b.get("/admin/services")
	if code != http.StatusOK {
		t.Fatalf("admin page: %d\n%s", code, body)
	}
	for _, want := range []string{`id="svc-tutor-claude"`, `id="svc-tutor-openai"`, `id="svc-tutor-kimi"`,
		`name="use_claude"`, `name="rank_claude"`, `name="s_kimi_api_key"`, `name="s_openai_model"`, "<dt>cut_off</dt><dd>fail</dd>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `name="s_providers"`) || strings.Contains(body, `name="s_cut_off"`) && strings.Count(body, `name="s_cut_off"`) > 1 {
		t.Error("providers is derived from the cards; cut_off is the routing's on tutor's card")
	}
	// A provider not in use is one line, its tick box: its settings show
	// once ticked, and ask the browser for nothing — one provider saves with
	// another's model left empty.
	if !strings.Contains(body, `<div class="provider-settings" data-dd-show-if="use_kimi=1" hidden>`) {
		t.Error("an unticked provider's settings are hidden until it is ticked")
	}
	if strings.Contains(body, `name="s_kimi_model" value="" required`) || !strings.Contains(body, "Required to use kimi.") {
		t.Error("kimi's model is required only for using kimi, not by the browser")
	}
	// Claude and Kimi in use, Kimi first.
	code, body, _ = b.post("/admin/services", url.Values{"listener": {"tutor"},
		"use_claude": {"1"}, "rank_claude": {"2"}, "s_claude_model": {"claude-test"}, "s_claude_api_key": {"sk_test_abc"},
		"use_kimi": {"1"}, "rank_kimi": {"1"}, "s_kimi_model": {"kimi-test"}, "s_kimi_api_key": {"shh-kimi"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", code, extractAlert(body))
	}
	if err := a.Reg.Unconfigured("tutor"); err != nil {
		t.Fatalf("configured: %v", err)
	}
	if s := a.Reg.Settings("tutor"); s["providers"] != "kimi, claude" || s["claude_api_key"] != "sk_test_abc" || s["kimi_api_key"] != "shh-kimi" {
		t.Fatalf("settings: %v", s)
	}
	code, body, _ = b.get("/admin/services")
	if !strings.Contains(body, `<div class="provider-settings" data-dd-show-if="use_kimi=1">`) || !strings.Contains(body, `data-dd-show-if="use_openai=1" hidden`) {
		t.Error("a provider in use shows its settings, the others not")
	}
	if k, c, o := strings.Index(body, `id="svc-tutor-kimi"`), strings.Index(body, `id="svc-tutor-claude"`), strings.Index(body, `id="svc-tutor-openai"`); !(k < c && c < o) {
		t.Error("the providers in use come first, in their order")
	}
	if code != http.StatusOK || !strings.Contains(body, `name="use_kimi" value="1" checked`) || !strings.Contains(body, `name="rank_kimi" min="1" step="1" value="1"`) || !strings.Contains(body, `name="rank_claude" min="1" step="1" value="2"`) || strings.Contains(body, `name="use_openai" value="1" checked`) {
		t.Fatalf("the cards after the save:\n%s", body)
	}
	if strings.Contains(body, "sk_test_abc") || strings.Contains(body, "shh-kimi") || !strings.Contains(body, `name="clear_kimi_api_key"`) {
		t.Fatal("a provider's secret is never shown again")
	}
	// OpenAI ticked without its key: the listener waits, and says why.
	code, body, _ = b.post("/admin/services", url.Values{"listener": {"tutor"}, "use_kimi": {"1"}, "use_openai": {"1"}, "s_openai_model": {"gpt-test"}})
	if code != http.StatusSeeOther {
		t.Fatalf("save openai: %d\n%s", code, extractAlert(body))
	}
	if err := a.Reg.Unconfigured("tutor"); err == nil || !strings.Contains(err.Error(), "openai_api_key is required") {
		t.Fatalf("openai without its key: %v", err)
	}
	if s := a.Reg.Settings("tutor"); s["providers"] != "openai, kimi" {
		t.Fatalf("providers: %q", s["providers"])
	}
	// Nothing ticked: the providers setting is forgotten.
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"tutor"}}); code != http.StatusSeeOther {
		t.Fatalf("save none: %d\n%s", code, extractAlert(body))
	}
	if s := a.Reg.Settings("tutor"); s["providers"] != "" {
		t.Fatalf("providers forgotten: %q", s["providers"])
	}
}

// A card shows only its mandatory settings; the others fold under Advanced.
// A setting that is one of a few choices is a select, and the settings of
// the other choices are drawn hidden (showif.js switches them): the media
// listener keeps its files in the media library unless a bucket is chosen.
func TestServiceConfigurationAdvancedAndChoices(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	t.Setenv("DD_MEDIA_TOKEN", "dmt_test")
	dir := servicesFixture(t, true)
	os.WriteFile(filepath.Join(dir, "routing", "walkclub.yaml"), []byte(fmt.Sprintf(`
listeners:
  db:       {type: sqlite, dsn: %q}
  library:  {type: media}
routes:
  default: {source: db, flows_to: [db]}
`, filepath.Join(dir, "club.db"))), 0o644)
	_, srv := newServicesApp(t, dir, []byte("a-token-key-shared-by-the-nodes"))
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	code, body, _ := b.get("/admin/services")
	if code != http.StatusOK {
		t.Fatalf("admin page: %d\n%s", code, body)
	}
	card := body[strings.Index(body, `id="svc-library"`):]
	adv := strings.Index(card, `<details class="advanced"`)
	if adv < 0 {
		t.Fatalf("no Advanced fold:\n%s", card)
	}
	if k := strings.Index(card, `name="s_token"`); k < 0 || k > adv {
		t.Errorf("the library's token is a mandatory setting, shown before the fold")
	}
	if s := strings.Index(card, `name="s_store"`); s < adv || !strings.Contains(card, `<select id="f-s_store" name="s_store"`) || !strings.Contains(card, `<option value="dd-media" selected>`) {
		t.Errorf("the store is an optional choice, a select under Advanced, the media library chosen")
	}
	for _, f := range []string{"s_bucket", "s_access_key", "s_endpoint"} {
		i := strings.Index(card, `data-dd-field="`+f+`"`)
		if i < 0 {
			t.Errorf("%s is drawn", f)
			continue
		}
		if tag := card[i : i+strings.Index(card[i:], ">")]; !strings.Contains(tag, "data-dd-show-if=") || !strings.Contains(tag, " hidden") {
			t.Errorf("%s belongs to a bucket choice and is hidden while the media library is chosen: %s", f, tag)
		}
	}
	if !strings.Contains(body, "/_dd/showif") {
		t.Error("the page loads showif.js")
	}
}

// Settings saved on one node reach the app's other nodes (sharing its
// database): each reads them again on the Service Configuration page and
// every settingsEvery, and opens the destination with them.
func TestServiceSettingsReachOtherNodes(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	other, srv2 := newServicesApp(t, dir, key)
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"coach"}, "s_claude_api_key": {"sk-test"}}); code != http.StatusSeeOther {
		t.Fatalf("save coach: %d\n%s", code, extractAlert(body))
	}
	if a.Reg.Unconfigured("coach") != nil || other.Reg.Unconfigured("coach") == nil {
		t.Fatalf("the save opens coach on its node alone, at first: %v / %v", a.Reg.Unconfigured("coach"), other.Reg.Unconfigured("coach"))
	}
	// The other node's page reads the settings again before showing them.
	b2 := *b // the same signed-in admin (cookies go by host, not port)
	b2.base = srv2.URL
	code, body, _ := b2.get("/admin/services")
	if code != http.StatusOK || other.Reg.Unconfigured("coach") != nil {
		t.Fatalf("the other node's page: %d %v", code, other.Reg.Unconfigured("coach"))
	}
	if strings.Contains(body, "claude_api_key is required") {
		t.Fatal("the page shows coach as configured")
	}
	// A setting forgotten on the first node: the other node's pass closes it.
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"coach"}, "clear_claude_api_key": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("forget: %d\n%s", code, extractAlert(body))
	}
	other.syncSettings(context.Background())
	if other.Reg.Unconfigured("coach") == nil {
		t.Fatal("the other node waits again once the key is forgotten")
	}
}

// With a change log (as every published app runs), a stored setting reaches
// the database a moment after the save: the save opens the destination with
// what it stored, not with a read of the database that may not show it yet.
func TestServiceSaveOpensWithLog(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("a-token-key-shared-by-the-nodes"), LogDir: filepath.Join(dir, "log"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	for i, k := range []string{"sk-first", "sk-second"} {
		if code, body, _ := b.post("/admin/services", url.Values{"listener": {"coach"}, "s_claude_api_key": {k}}); code != http.StatusSeeOther {
			t.Fatalf("save %d: %d\n%s", i, code, extractAlert(body))
		}
		if err := a.Reg.Unconfigured("coach"); err != nil {
			t.Fatalf("save %d: the destination opens with the key just saved: %v", i, err)
		}
		if got := a.Reg.Settings("coach")["claude_api_key"]; got != k {
			t.Fatalf("save %d: opened with %q", i, got)
		}
	}
	// Forgetting it closes it again at once.
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"coach"}, "clear_claude_api_key": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("forget: %d\n%s", code, extractAlert(body))
	}
	if a.Reg.Unconfigured("coach") == nil {
		t.Fatal("forgotten: waits for a key again")
	}
}

// A kind of service the server offers is under Unused services. An owner
// activates one — the same kind twice, each named by the server (the kind,
// then <kind>_2) — and gives it its keys in advance; nothing is sent to it, and the
// page says the next step is the app developer's. Hooked up under that name
// in the routing, it opens with the settings the owner stored.
func TestUnusedServices(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")

	_, body, _ := b.get("/admin/services")
	for _, want := range []string{`<details>`, `<summary><strong>Unused services</strong>`, `id="unused-elasticsearch"`, `id="unused-llm"`, `name="op" value="activate"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `id="unused-sqlite"`) || strings.Contains(body, `id="unused-signin"`) || strings.Contains(body, `id="unused-appbuilder"`) {
		t.Error("a store, sign-in and an operator's service are not services to activate")
	}
	for _, bad := range []url.Values{
		{"op": {"activate"}, "type": {"nope"}, "name": {"x"}},
		{"op": {"activate"}, "type": {"sqlite"}, "name": {"x"}},
	} {
		if code, _, _ := b.post("/admin/services", bad); code != http.StatusBadRequest {
			t.Fatalf("activating %v: %d", bad, code)
		}
	}
	// no name is asked for, and none is taken: the server names it
	if strings.Contains(body, `name="name"`) || !strings.Contains(body, `>Activate elasticsearch</button>`) {
		t.Error("the owner is asked to name a service, or its button does not say what it activates")
	}
	// a kind with nothing for an owner to give is not offered
	if strings.Contains(body, `id="unused-imagefetch"`) || strings.Contains(body, `id="unused-jsonhttp"`) {
		t.Error("a kind of service with nothing to configure is offered to activate")
	}
	for _, name := range []string{"elasticsearch", "elasticsearch_2"} { // the same kind, twice: named by the server
		code, body, loc := b.post("/admin/services", url.Values{"op": {"activate"}, "type": {"elasticsearch"}, "name": {"ignored"}})
		if code != http.StatusSeeOther || !strings.HasSuffix(loc, "#svc-"+name) {
			t.Fatalf("activate %s: %d %s %s", name, code, loc, extractAlert(body))
		}
	}
	_, body, _ = b.get("/admin/services")
	for _, want := range []string{`id="svc-elasticsearch"`, `id="svc-elasticsearch_2"`, `Next step:`, `ask your app developer to hook <code>elasticsearch</code> up`, `name="s_url"`, `Deactivate elasticsearch`, `id="unused-elasticsearch"`} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, `name="s_private_network"`) || !strings.Contains(body, `name="s_ca"`) {
		t.Error("a setting that is the operator's is not on a card; the cluster's certificate authority is")
	}
	if code, _, _ := b.post("/admin/services", url.Values{"listener": {"elasticsearch_2"}, "s_url": {"https://10.0.0.5:9200"}, "s_private_network": {"true"}}); code != http.StatusSeeOther {
		t.Fatalf("a save that tries it: %d", code)
	}
	if v, _ := storedSettings(context.Background(), a.Reg, key, a.log); v["elasticsearch_2"]["private_network"] != "" {
		t.Fatalf("an owner cannot store the operator's setting: %v", v["elasticsearch_2"])
	}
	if _, in := a.Reg.Listeners()["elasticsearch"]; in {
		t.Fatal("an activated service is not part of the running app")
	}
	// Its keys, in advance: kept sealed, and the card says configured.
	if code, body, _ := b.post("/admin/services", url.Values{"listener": {"elasticsearch"}, "s_url": {"https://logs.example:9200"}, "s_api_key": {"k-secret-123"}, "s_index": {"walks"}}); code != http.StatusSeeOther {
		t.Fatalf("its settings: %d %s", code, extractAlert(body))
	}
	_, body, _ = b.get("/admin/services?saved=elasticsearch")
	if !strings.Contains(body, "Saved elasticsearch: configured. Next step: ask your app developer to hook it up.") || strings.Contains(body, "k-secret-123") {
		t.Fatalf("saved, and told the next step; the key is not shown:\n%s", extractAlert(body))
	}
	values, secrets := storedSettings(context.Background(), a.Reg, key, a.log)
	if values["elasticsearch"]["url"] != "https://logs.example:9200" || values["elasticsearch"]["api_key"] != "k-secret-123" || !secrets["elasticsearch"]["api_key"] || values[activatedSettings]["elasticsearch"] != "elasticsearch" {
		t.Fatalf("stored for every node: %v", values)
	}
	// Deactivated: gone, with its settings.
	if code, body, _ := b.post("/admin/services", url.Values{"op": {"deactivate"}, "listener": {"elasticsearch_2"}}); code != http.StatusSeeOther {
		t.Fatalf("deactivate: %d %s", code, extractAlert(body))
	}
	if code, _, _ := b.post("/admin/services", url.Values{"op": {"deactivate"}, "listener": {"coach"}}); code != http.StatusBadRequest {
		t.Fatalf("a service of the routing is not deactivated here: %d", code)
	}
	if _, body, _ = b.get("/admin/services"); strings.Contains(body, `id="svc-elasticsearch_2"`) {
		t.Error("a deactivated service has no card")
	}
	// The developer hooks it up: the routing names it as the owner did, and
	// it opens with the settings stored — no key in the routing file.
	srv.Close()
	a.Close()
	os.WriteFile(filepath.Join(dir, "routing", "logs.yaml"), []byte("listeners:\n  elasticsearch: {type: elasticsearch}\n"), 0o644)
	a2, _ := newServicesApp(t, dir, key)
	if err := a2.Reg.Unconfigured("elasticsearch"); err != nil || a2.Reg.Settings("elasticsearch")["api_key"] != "k-secret-123" {
		t.Fatalf("hooked up, it opens with what the owner stored: %v", err)
	}
	if _, still := a2.activatedServices()["elasticsearch"]; still {
		t.Error("named by the routing, it is the routing's own")
	}
}

// A running service with nothing an owner must give — the logging a built
// app is given, its address and key from the environment; a fetcher of
// pictures — is the app's permanent configuration: it is not on the page.
// One that still needs its key is.
func TestAServiceWithNothingToSetUpIsNotOnThePage(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	t.Setenv("DD_LOG_URL", "https://logs.example:9200")
	t.Setenv("DD_LOG_KEY", "k-log")
	os.WriteFile(filepath.Join(dir, "routing", "logs.yaml"), []byte("listeners:\n  pics: {type: imagefetch}\n  logs: {type: elasticsearch, role: append, url_env: DD_LOG_URL, api_key_env: DD_LOG_KEY, index: app-logs}\nemits:\n  errors:\n    - {to: logs}\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "routing", "ops.yaml"), []byte("listeners:\n  ops: {type: elasticsearch, admin: hidden, index: ops}\n"), 0o644)
	a, srv := newServicesApp(t, dir, []byte("a-token-key-shared-by-the-nodes"))
	if err := a.Reg.Unconfigured("logs"); err != nil {
		t.Fatalf("the fixture's logging does not open: %v", err)
	}
	b := newBrowser(t, srv)
	b.signup("admin@example.com", "Admin")
	_, body, _ := b.get("/admin/services")
	for _, gone := range []string{`id="svc-pics"`, `id="svc-logs"`, "k-log", "logs.example"} {
		if strings.Contains(body, gone) {
			t.Errorf("the page has %q: a service with nothing to set up is on it", gone)
		}
	}
	if !strings.Contains(body, `id="svc-copies"`) {
		t.Error("a service that needs its keys is not on the page")
	}
	// … and is not changed by a form sent to the page all the same
	if code, _, _ := b.post("/admin/services", url.Values{"listener": {"logs"}, "s_timeout": {"1s"}, "s_index": {"other"}}); code != http.StatusBadRequest {
		t.Errorf("a save sent for the logging: %d, want it refused", code)
	}
	if v, _ := storedSettings(context.Background(), a.Reg, []byte("a-token-key-shared-by-the-nodes"), a.log); len(v["logs"]) != 0 {
		t.Errorf("something was stored for the logging: %v", v["logs"])
	}
	// A service the routing marks admin: hidden is not on the page even while it
	// does not open (it lacks its keys), and is not given them there.
	if a.Reg.Unconfigured("ops") == nil || !a.Reg.Routing.NotAdmins["ops"] {
		t.Fatal("the fixture: ops is to be marked, and not open")
	}
	if _, told := a.Reg.Routing.Listeners["ops"].Settings["admin"]; told {
		t.Error("the mark is given to the listener as a setting")
	}
	if _, body, _ := b.get("/admin/services"); strings.Contains(body, `id="svc-ops"`) || !strings.Contains(body, `id="svc-copies"`) {
		t.Error("a service marked admin: hidden is on the page (or the page is not drawn)")
	}
	if code, _, _ := b.post("/admin/services", url.Values{"listener": {"ops"}, "s_url": {"https://x.example:9200"}, "s_api_key": {"k"}}); code != http.StatusBadRequest {
		t.Errorf("a save sent for a hidden service: %d, want it refused", code)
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

// A setting saved without the page reopening its destination — as one saved
// on another node reaches this one — opens it as soon as the saved record is
// applied here (the data view's notice), read from memory: not on the next
// pass of the timer, and not only once the change log has reached the
// database. And how Search Console went is kept with the settings, for every
// node to say the same.
func TestSettingsOpenAsTheyArrive(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	was := settingsEvery
	settingsEvery = time.Hour // only the notice can do it
	defer func() { settingsEvery = was }()
	dir := servicesFixture(t, true)
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("a-token-key-shared-by-the-nodes"), LogDir: filepath.Join(dir, "log"),
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	ctx := context.Background()
	if err := a.storeSetting(ctx, 0, "coach", "claude_api_key", "sk-arrived", true); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for a.Reg.Settings("coach")["claude_api_key"] != "sk-arrived" {
		if time.Now().After(deadline) {
			t.Fatalf("the destination did not open with the setting as it arrived: %v", a.Reg.Unconfigured("coach"))
		}
		time.Sleep(20 * time.Millisecond)
	}

	a.googleSearchSet(ctx, 0, googleSearch{State: "waiting", Detail: "not seen yet", Method: "DNS_TXT", Proof: "google-site-verification=x"})
	stored, _ := storedSettingsFrom(ctx, a.Reg, cfg.TokenKey, a.log, true)
	if g := stored[googleSearchSettings]; g["state"] != "waiting" || g["detail"] != "not seen yet" || g["method"] != "DNS_TXT" {
		t.Fatalf("how Search Console went, as stored: %v", g)
	}
	a.google.mu.Lock()
	a.google.search = googleSearch{}
	a.google.mu.Unlock()
	a.syncSettingsFrom(ctx, true)
	if a.google.search.State != "waiting" {
		t.Fatalf("a node reading the settings: %+v", a.google.search)
	}
	a.googleSearchSet(ctx, 0, googleSearch{})
	if stored, _ := storedSettingsFrom(ctx, a.Reg, cfg.TokenKey, a.log, true); len(stored[googleSearchSettings]) != 0 {
		t.Fatalf("a verified site keeps no state: %v", stored[googleSearchSettings])
	}
}
