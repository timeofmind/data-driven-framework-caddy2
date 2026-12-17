package app

import (
	"context"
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

// The password reset is the accounts package's, where the app routes mail:
// /forgot makes a reset for the login, mailed (by the mail listener, named by
// its role) only to an account's, with a link /reset/<code>; the answer is the
// same either way. The link takes a new password, asked twice, sets it on the
// account, ends the code and signs the person in.
func TestPasswordReset(t *testing.T) {
	dir := t.TempDir()
	if err := copyDir(fixtureApp, dir); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(dir, "routing"), 0o755)
	os.WriteFile(filepath.Join(dir, "routing", "walkclub.yaml"), []byte(`
listeners:
  db:   {type: sqlite, dsn: `+filepath.Join(dir, "club.db")+`}
  mail: {type: smtp, host: 127.0.0.1, port: 1, starttls: off, from: club@example.org}
routes:
  default: {source: db, flows_to: [db]}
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
	ann.post("/logout", url.Values{"_view": {"sign_out"}, "_csrf": {ann.csrf("/c/routes/new")}})
	if code, body, _ := ann.get("/login"); code != 200 || !strings.Contains(body, `href="/forgot"`) {
		t.Errorf("the sign-in page offers the forgotten-password link: %d", code)
	}
	// An unknown login: the same answer, no mail.
	if code, _, loc := ann.post("/forgot", url.Values{"_view": {"forgot"}, "login": {"nobody@example.com"}}); code != 303 || loc != "/forgot/sent" {
		t.Errorf("forgot, unknown: %d %s", code, loc)
	}
	select {
	case m := <-mails:
		t.Errorf("a mail for an unknown login: %+v", m)
	case <-time.After(300 * time.Millisecond):
	}
	// The account (its login as typed in another case): a mail with the link.
	if code, _, loc := ann.post("/forgot", url.Values{"_view": {"forgot"}, "login": {"Ann@Example.com"}}); code != 303 || loc != "/forgot/sent" {
		t.Errorf("forgot: %d %s", code, loc)
	}
	var m sent
	select {
	case m = <-mails:
	case <-time.After(3 * time.Second):
		t.Fatal("no mail")
	}
	linkRE := regexp.MustCompile(`/reset/([0-9]+\.[^\s]+)`)
	codes := linkRE.FindStringSubmatch(m.body)
	if m.to != "ann@example.com" || !strings.Contains(m.subject, "Reset your password") || codes == nil {
		t.Fatalf("the mail: %+v", m)
	}
	at := "/reset/" + codes[1]
	if code, body, _ := ann.get(at); code != 200 || !strings.Contains(body, `name="password"`) || !strings.Contains(body, `name="password_confirm"`) {
		t.Fatalf("the reset page: %d", code)
	}
	if code, body, _ := ann.post(at, url.Values{"_view": {"new_password"}, "password": {"a new password"}, "password_confirm": {"another"}}); code == 303 || !strings.Contains(body, "doesn&#39;t match") {
		t.Errorf("mismatch: %d", code)
	}
	if code, _, loc := ann.post(at, url.Values{"_view": {"new_password"}, "password": {"a new password"}, "password_confirm": {"a new password"}}); code != 303 || loc == "" {
		t.Fatalf("reset: %d %s", code, loc)
	}
	if code, _, h := ann.get("/me"); code != 303 || !strings.HasPrefix(h.Get("Location"), "/c/members/") {
		t.Errorf("signed in after the reset: %d %s", code, h.Get("Location"))
	}
	if code, _, _ := newBrowser(t, srv).get(at); code != http.StatusNotFound {
		t.Errorf("the code spent: %d", code)
	}
	ben := newBrowser(t, srv)
	if code, body, _ := ben.post("/login", url.Values{"_view": {"sign_in"}, "email": {"ann@example.com"}, "pw": {"long enough pw"}}); code == 303 || !strings.Contains(body, "match an account") {
		t.Errorf("the old password: %d", code)
	}
	if code, _, loc := ben.post("/login", url.Values{"_view": {"sign_in"}, "email": {"ann@example.com"}, "pw": {"a new password"}}); code != 303 || loc == "" {
		t.Errorf("the new password: %d %s", code, loc)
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

// An app that routes no mail offers no reset: nothing on the sign-in page,
// and no /forgot.
func TestNoResetWithoutMail(t *testing.T) {
	_, srv := newTestApp(t)
	br := newBrowser(t, srv)
	if code, body, _ := br.get("/login"); code != 200 || strings.Contains(body, `href="/forgot"`) {
		t.Errorf("the sign-in page offers a reset the app does not have: %d", code)
	}
	for _, path := range []string{"/forgot", "/reset/1.abc.def"} {
		if code, _, _ := br.get(path); code != http.StatusNotFound {
			t.Errorf("%s without mail: %d", path, code)
		}
	}
}
