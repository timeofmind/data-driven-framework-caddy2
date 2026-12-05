package app

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-listeners/mail"
)

// The password reset: /forgot saves a reset record for an account, which
// the routing sends to the mail listener — the template from the database
// when there is one of that name, else the app's file — with a link;
// /reset?code=… names the account, takes the new password once, and signs
// the person in. The answer to /forgot never says whether an account exists.
func TestPasswordReset(t *testing.T) {
	// The fixture with a routing that sends resets to a mail listener (the
	// test captures what it would send).
	dir := t.TempDir()
	if err := copyDir(fixtureApp, dir); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "routing"), 0o755)
	os.WriteFile(filepath.Join(dir, "routing", "walkclub.yaml"), []byte(`
listeners:
  db:   {type: sqlite, dsn: `+filepath.Join(dir, "club.db")+`}
  mail: {type: smtp, host: 127.0.0.1, port: 1, starttls: off, from: club@example.org, template_class: MailTemplate, templates: mail}
routes:
  default: {source: db, flows_to: [db]}
  PasswordReset: {source: db, flows_to: [db, {listener: mail, template: password-reset}]}
`), 0o644)
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	a, srv := newTestAppAt(t, dir)
	ml := endpointOf[*mail.Mailer](t, a, "mail")
	type sent struct{ to, subject, body string }
	mails := make(chan sent, 4)
	ml.Send = func(ctx context.Context, to, subject, body string) error {
		mails <- sent{to, subject, body}
		return nil
	}
	ann := newBrowser(t, srv)
	ann.signup("ann@example.com", "Ann")
	ann.post("/logout", url.Values{"_csrf": {ann.csrf("/c/routes/new")}})
	if code, body, _ := ann.get("/login"); code != 200 || !strings.Contains(body, `href="/forgot"`) {
		t.Errorf("the sign-in page offers the forgotten-password link: %d", code)
	}
	// An unknown login: the same answer, no mail.
	code, body, _ := ann.post("/forgot", url.Values{"login": {"nobody@example.com"}})
	if code != 200 || !strings.Contains(body, "is on its way") {
		t.Errorf("forgot, unknown: %d %s", code, extractAlert(body))
	}
	select {
	case m := <-mails:
		t.Errorf("a mail for an unknown login: %+v", m)
	case <-time.After(300 * time.Millisecond):
	}
	// The account: a mail with the link, from the app's file template.
	code, body, _ = ann.post("/forgot", url.Values{"login": {"ann@example.com"}})
	if code != 200 || !strings.Contains(body, "is on its way") {
		t.Errorf("forgot: %d %s", code, extractAlert(body))
	}
	var m sent
	select {
	case m = <-mails:
	case <-time.After(3 * time.Second):
		t.Fatal("no mail")
	}
	linkRE := regexp.MustCompile(`/reset\?code=([0-9a-f]{32})`)
	codes := linkRE.FindStringSubmatch(m.body)
	if m.to != "ann@example.com" || !strings.Contains(m.subject, "Reset your Walk Club password") || codes == nil || !strings.Contains(m.body, "Hello Ann") {
		t.Fatalf("the mail: %+v", m)
	}
	// The reset page names the account; a mismatch is refused; the new password is set and signs in.
	code, body, _ = ann.get("/reset?code=" + codes[1])
	if code != 200 || !strings.Contains(body, "ann@example.com") || !strings.Contains(body, `name="password"`) {
		t.Errorf("the reset page: %d", code)
	}
	tok := ann.csrf("/reset?code=" + codes[1]) // the token comes from the page with the form, not a bare /reset
	code, body, _ = ann.post("/reset", url.Values{"_csrf": {tok}, "code": {codes[1]}, "password": {"a new password"}, "password_confirm": {"another"}})
	if code != 200 || !strings.Contains(body, "passwords don") {
		t.Errorf("mismatch: %d", code)
	}
	code, _, loc := ann.post("/reset", url.Values{"_csrf": {tok}, "code": {codes[1]}, "password": {"a new password"}, "password_confirm": {"a new password"}})
	if code != 303 || loc == "" {
		t.Fatalf("reset: %d %s", code, loc)
	}
	if code, body, _ := ann.get("/me"); code != 303 && !strings.Contains(body, "Ann") {
		t.Errorf("signed in after the reset: %d", code)
	}
	if code, body, _ := ann.get("/reset?code=" + codes[1]); code != 200 || !strings.Contains(body, "not valid any more") {
		t.Errorf("the code spent: %d", code)
	}
	ben := newBrowser(t, srv)
	if code, body, _ := ben.post("/login", url.Values{"login": {"ann@example.com"}, "password": {"long enough pw"}}); code != 200 || !strings.Contains(body, "match an account") {
		t.Errorf("the old password: %d", code)
	}
	if code, _, loc := ben.post("/login", url.Values{"login": {"ann@example.com"}, "password": {"a new password"}}); code != 303 || loc == "" {
		t.Errorf("the new password: %d %s", code, loc)
	}
	// A template in the database replaces the file's.
	tm := a.Reg.MustClass("MailTemplate")
	if err := tm.Save(context.Background(), tm.New(map[string]any{"name": "password-reset", "to": "{{.member.email}}", "subject": "From the database", "body": "{{.base_url}}/reset?code={{.record.code}} {{fill \"for {who}\"}}", "vars": "who: \"{{.member.name}}\""})); err != nil {
		t.Fatal(err)
	}
	ben.post("/forgot", url.Values{"login": {"ann@example.com"}})
	select {
	case m = <-mails:
	case <-time.After(3 * time.Second):
		t.Fatal("no mail from the database template")
	}
	if m.subject != "From the database" || !strings.Contains(m.body, "for Ann") || !linkRE.MatchString(m.body) {
		t.Errorf("the database template: %+v", m)
	}
}

func copyDir(from, to string) error {
	return filepath.Walk(from, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(from, p)
		dst := filepath.Join(to, rel)
		if info.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
}

// The server sends no mail of its own. An app with no reset class offers no
// reset: nothing on the sign-in page, and no /forgot.
func TestNoResetWithoutItsClass(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := t.TempDir()
	if err := copyDir(fixtureApp, dir); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "app.yaml"))
	os.WriteFile(filepath.Join(dir, "app.yaml"), []byte(strings.Replace(string(b), "password_reset: {class: PasswordReset, expires: 1h}\n", "", 1)), 0o644)
	os.MkdirAll(filepath.Join(dir, "routing"), 0o755)
	os.WriteFile(filepath.Join(dir, "routing", "walkclub.yaml"), []byte(`
listeners:
  db:   {type: sqlite, dsn: `+filepath.Join(dir, "club.db")+`}
  mail: {type: smtp, host: 127.0.0.1, port: 1, starttls: off, from: club@example.org}
routes:
  default: {source: db, flows_to: [db]}
`), 0o644)
	_, srv := newTestAppAt(t, dir)
	br := newBrowser(t, srv)
	if code, body, _ := br.get("/login"); code != 200 || strings.Contains(body, `href="/forgot"`) {
		t.Errorf("the sign-in page offers a reset the app does not have: %d", code)
	}
	for _, path := range []string{"/forgot", "/reset?code=0123456789abcdef0123"} {
		if code, _, _ := br.get(path); code != http.StatusNotFound {
			t.Errorf("%s without a reset class: %d", path, code)
		}
	}
}

// An admin's sign-in link is a record of every app's model, and reaches its
// admin as any record reaches mail: by the class's route to the app's mail
// listener, which the server gives it when the routing has none. The
// address is held on the record for that alone — never by an app with no
// listener to send it — and forgotten fifteen minutes later, or once its
// admin has signed in through it.
func TestAdminLinkMailed(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	files, _ := filepath.Glob(filepath.Join(dir, "routing", "*.yaml"))
	added := false
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if i := strings.Index(string(b), "  copies: {type: s3"); i >= 0 {
			os.WriteFile(f, []byte(string(b[:i])+"  mail:   {type: smtp, host: 127.0.0.1, port: 1, starttls: off, from: club@example.org}\n"+string(b[i:])), 0o644)
			added = true
		}
	}
	if !added {
		t.Fatal("the fixture's routing has no place for a mail listener")
	}
	a, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
	ctx := context.Background()
	type sent struct{ to, subject, body string }
	mails := make(chan sent, 4)
	endpointOf[*mail.Mailer](t, a, "mail").Send = func(ctx context.Context, to, subject, body string) error {
		mails <- sent{to, subject, body}
		return nil
	}
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Admin")
	bea := newBrowser(t, srv)
	bea.signup("bea@example.com", "Bea")
	code, body, _ := owner.post("/admin/admins", url.Values{"action": {"add"}, "login": {"bea@example.com"}, "level": {"2"}})
	shown := inviteRE.FindStringSubmatch(body)
	if code != http.StatusOK || shown == nil {
		t.Fatalf("bea made an admin: %d\n%s", code, extractAlert(body))
	}
	link := html.UnescapeString(shown[1])
	var m sent
	select {
	case m = <-mails:
	case <-time.After(5 * time.Second):
		t.Fatal("the link was not mailed")
	}
	if m.to != "bea@example.com" || !strings.Contains(m.subject, "Your admin sign-in link for") || !strings.Contains(m.body, strings.TrimPrefix(link, srv.URL)) || !strings.Contains(m.body, "days after each time you sign in") {
		t.Fatalf("the mail: %+v\nthe link shown: %s", m, link)
	}
	if r := a.linkFor(ctx, "bea@example.com"); r == nil || r.String("link") == "" {
		t.Fatal("the address is held until its admin has it")
	}
	// Held past its time (a node that stopped before its timer): forgotten the
	// next time the app looks, and at once when asked.
	r := a.linkFor(ctx, "bea@example.com")
	r.Values["renewed_at"] = time.Now().UTC().Add(-linkHeld - time.Minute).Format(timeLayout)
	if err := a.loginLinks().Save(ctx, r); err != nil {
		t.Fatal(err)
	}
	a.forgetOldLinks(ctx)
	if r := a.linkFor(ctx, "bea@example.com"); r == nil || r.String("link") != "" {
		t.Errorf("the address is still held after its time: %v", r.Values)
	}
	// Signed in through it: only the hash is kept.
	fresh := newBrowser(t, srv)
	if code, _, loc := fresh.post(strings.TrimPrefix(link, srv.URL), url.Values{"password": {"long enough pw"}}); code != http.StatusSeeOther {
		t.Fatalf("bea signing in at her link: %d %s", code, loc)
	}
	if r := a.linkFor(ctx, "bea@example.com"); r == nil || r.String("link") != "" {
		t.Errorf("the address is still held after the sign-in: %v", r.Values)
	}
	select {
	case m = <-mails:
		t.Errorf("mailed again: %+v", m)
	case <-time.After(300 * time.Millisecond):
	}
}

// An app with no listener to mail a link never holds its address: only the
// hash of its key is kept, from the start.
func TestAdminLinkNotHeldWithoutMail(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	a, srv := newServicesApp(t, servicesFixture(t, true), []byte("0123456789abcdef0123456789abcdef"))
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Admin")
	bea := newBrowser(t, srv)
	bea.signup("bea@example.com", "Bea")
	code, body, _ := owner.post("/admin/admins", url.Values{"action": {"add"}, "login": {"bea@example.com"}, "level": {"2"}})
	if code != http.StatusOK || inviteRE.FindStringSubmatch(body) == nil {
		t.Fatalf("bea made an admin: %d\n%s", code, extractAlert(body))
	}
	r := a.linkFor(context.Background(), "bea@example.com")
	if r == nil || r.String("token_hash") == "" {
		t.Fatal("no link was made")
	}
	if r.String("link") != "" {
		t.Errorf("the address is held though nothing will send it: %q", r.String("link"))
	}
}
