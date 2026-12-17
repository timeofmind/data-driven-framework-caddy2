package app

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-listeners/signin"
)

// fakeProvider is an OpenID Connect provider: it answers discovery, and its
// token endpoint gives the ID token the test set for the next sign-in, if
// the code, the secret and the PKCE verifier are right.
type fakeProvider struct {
	srv       *httptest.Server
	claims    map[string]any // the next ID token's
	challenge string         // the code challenge the browser was sent with
}

func newFakeProvider(t *testing.T) *fakeProvider {
	f := &fakeProvider{}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]string{"issuer": f.srv.URL, "authorization_endpoint": f.srv.URL + "/auth", "token_endpoint": f.srv.URL + "/token"})
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if r.PostForm.Get("client_secret") != "s3cret" || r.PostForm.Get("code") != "the-code" || r.PostForm.Get("client_id") != "client-1" ||
			base64.RawURLEncoding.EncodeToString(sum[:]) != f.challenge || !strings.HasSuffix(r.PostForm.Get("redirect_uri"), "/signin/back") {
			w.WriteHeader(http.StatusBadRequest)
			json.NewEncoder(w).Encode(map[string]string{"error": "invalid_grant"})
			return
		}
		body, _ := json.Marshal(f.claims)
		tok := "e30." + base64.RawURLEncoding.EncodeToString(body) + ".sig"
		json.NewEncoder(w).Encode(map[string]string{"id_token": tok, "access_token": "x"})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

// until asks for path until it answers other than a page that asks to be
// asked again (a redirect's wait), and returns that answer.
func untilAnswered(t *testing.T, b *browser, path string) (int, string, http.Header) {
	t.Helper()
	for i := 0; ; i++ {
		code, body, h := b.get(path)
		if h.Get("Refresh") == "" || i == 150 {
			return code, body, h
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// through takes a browser through a sign-in with the provider as the person
// the claims describe: the button, on to the provider, and back. It returns
// the way back's last answer, and the address the browser came back to.
func (f *fakeProvider) through(t *testing.T, b *browser, claims map[string]any) (int, string, http.Header, string) {
	t.Helper()
	code, body, loc := b.post("/login", url.Values{"_view": {"signin_oidc"}})
	if code != http.StatusSeeOther || !strings.HasPrefix(loc, "/signin/go/") {
		t.Fatalf("the button: %d %s\n%s", code, loc, extractAlert(body))
	}
	code, body, h := untilAnswered(t, b, loc)
	if code != http.StatusFound || !strings.HasPrefix(h.Get("Location"), f.srv.URL+"/auth?") {
		t.Fatalf("on to the provider: %d %s\n%s", code, h.Get("Location"), body)
	}
	u, _ := url.Parse(h.Get("Location"))
	q := u.Query()
	if q.Get("response_type") != "code" || q.Get("client_id") != "client-1" || q.Get("code_challenge_method") != "S256" || !strings.Contains(q.Get("scope"), "email") ||
		!strings.HasSuffix(q.Get("redirect_uri"), "/signin/back") {
		t.Fatalf("what the provider was asked: %v", q)
	}
	f.challenge = q.Get("code_challenge")
	f.claims = map[string]any{"iss": f.srv.URL, "aud": "client-1", "exp": time.Now().Add(time.Minute).Unix(), "nonce": q.Get("nonce")}
	for k, v := range claims {
		f.claims[k] = v
	}
	back := "/signin/back?code=the-code&state=" + url.QueryEscape(q.Get("state"))
	code, body, h = untilAnswered(t, b, back)
	return code, body, h, back
}

// Sign-in providers, the signin package: an app whose routing names a
// signin listener has the Sign-in page they are set up on; offered on the
// sign-in and sign-up pages from then on; accounts matched by the verified
// email, joined by their password once; someone new gets an account, or —
// where the admin asks — chooses a password too.
func TestSigninProviders(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	idp := newFakeProvider(t)
	was := signin.Client
	signin.Client = idp.srv.Client()
	defer func() { signin.Client = was }()

	// An app whose routing names no signin listener has no Sign-in page.
	{
		dir := servicesFixture(t, true)
		os.RemoveAll(filepath.Join(dir, "theme"))
		_, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
		owner := newBrowser(t, srv)
		owner.owner("admin@example.com", "Owner")
		if code, _, _ := owner.get("/admin/sign-in"); code != http.StatusNotFound {
			t.Fatalf("the page without the listener: %d", code)
		}
		if _, body, _ := owner.get("/admin/admins"); strings.Contains(body, ">Sign-in</a>") {
			t.Fatalf("the admin area names the page without the listener:\n%s", body)
		}
	}
	// The routing names one: the page is there, and not on the services page.
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	rf := filepath.Join(dir, "routing", "walkclub.yaml")
	rb, _ := os.ReadFile(rf)
	os.WriteFile(rf, []byte(strings.Replace(string(rb), "routes:", "  people: {type: signin}\nroutes:", 1)), 0o644)
	a, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
	ctx := context.Background()
	owner, bea := newBrowser(t, srv), newBrowser(t, srv)
	owner.owner("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")

	if _, body, _ := owner.get("/admin/services"); strings.Contains(body, `id="svc-people"`) {
		t.Fatalf("the signin listener is on the services page:\n%s", body)
	}
	if code, _, _ := bea.get("/admin/sign-in"); code != http.StatusForbidden && code != http.StatusNotFound {
		t.Fatalf("a member at the page: %d", code)
	}
	code, body, _ := owner.get("/admin/sign-in")
	if code != http.StatusOK || !strings.Contains(body, ">Sign-in</a>") || !strings.Contains(body, srv.URL+"/signin/back") {
		t.Fatalf("the page: %d\n%s", code, body)
	}
	if _, body, _ := newBrowser(t, srv).get("/login"); strings.Contains(body, "Continue with") {
		t.Fatalf("offered before it is set up:\n%s", body)
	}

	// Set up on the page: the secret kept sealed, the listener reopened with it.
	if code, body, _ := owner.post("/admin/sign-in", url.Values{"_view": {"signin_settings"}, "oidc": {"1"}, "oidc_label": {"Acme ID"},
		"oidc_issuer": {idp.srv.URL}, "oidc_client_id": {"client-1"}, "oidc_client_secret": {"s3cret"}}); code != http.StatusSeeOther {
		t.Fatalf("saving: %d\n%s", code, extractAlert(body))
	}
	if _, body, _ := owner.get("/admin/sign-in"); strings.Contains(body, "s3cret") {
		t.Fatal("the secret is on the page")
	}
	ready := false
	for turn := 1; turn < 100 && !ready; turn++ {
		a.Reg.AskDue(ctx, time.Now().Add(time.Duration(turn)*time.Hour))
		time.Sleep(30 * time.Millisecond)
		p, err := a.Reg.MustClass("DdSigninProvider").First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("name", "oidc")}})
		ready = err == nil && p.Bool("ready")
	}
	if !ready {
		t.Fatal("the provider is not ready once set up")
	}
	for _, p := range []string{"/login", "/signup"} {
		if _, body, _ := newBrowser(t, srv).get(p); !strings.Contains(body, "Continue with Acme ID") || strings.Contains(body, "Continue with Google") {
			t.Fatalf("%s does not offer it:\n%s", p, body)
		}
	}

	// Someone new: an account is made for the verified address, and found
	// again by the provider's id.
	cat := newBrowser(t, srv)
	code, body, h, back := idp.through(t, cat, map[string]any{"sub": "cat-1", "email": "Cat@Example.com", "email_verified": true, "name": "Cat  Flap"})
	if code != http.StatusFound || h.Get("Location") != "/" {
		t.Fatalf("a new person: %d %s\n%s", code, h.Get("Location"), body)
	}
	acc, err := authOf(t, a).First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("email", "cat@example.com")}})
	if err != nil || acc.String("name") != "Cat Flap" {
		t.Fatalf("the new account: %v %v", acc, err)
	}
	if code, _, h := cat.get("/me"); code != http.StatusSeeOther || !strings.HasSuffix(h.Get("Location"), "/"+itoa(acc.ID())) {
		t.Fatalf("signed in as: %d %s", code, h.Get("Location"))
	}
	// the way back is this browser's alone
	if code, _, _ := newBrowser(t, srv).get(back); code != http.StatusNotFound {
		t.Fatalf("another browser at the way back: %d", code)
	}
	again := newBrowser(t, srv)
	if code, _, h, _ := idp.through(t, again, map[string]any{"sub": "cat-1", "email": "cat.new@example.com", "email_verified": "true"}); code != http.StatusFound || h.Get("Location") != "/" {
		t.Fatalf("the same person again: %d", code)
	}
	if n, _ := authOf(t, a).Count(ctx, runtime.Query{}); n != 3 {
		t.Fatalf("accounts: %d, want 3", n)
	}
	if code, _, h := again.get("/me"); code != http.StatusSeeOther || !strings.HasSuffix(h.Get("Location"), "/"+itoa(acc.ID())) {
		t.Fatalf("the same person is another account: %s", h.Get("Location"))
	}

	finish := func(b *browser, claims map[string]any) string {
		t.Helper()
		code, body, h, _ := idp.through(t, b, claims)
		if code != http.StatusFound || !strings.HasPrefix(h.Get("Location"), "/signin/finish?") {
			t.Fatalf("not on to say what then: %d %s\n%s", code, h.Get("Location"), body)
		}
		_, body, _ = b.get(h.Get("Location"))
		return body
	}
	// An address the provider has not verified is nobody's.
	if body := finish(newBrowser(t, srv), map[string]any{"sub": "dan-1", "email": "dan@example.com"}); !strings.Contains(body, "has verified") {
		t.Fatalf("an unverified address:\n%s", body)
	}
	// An admin does not sign in this way, account or not.
	if body := finish(newBrowser(t, srv), map[string]any{"sub": "own-1", "email": "admin@example.com", "email_verified": true}); !strings.Contains(body, "their own link") {
		t.Fatalf("an owner:\n%s", body)
	}
	// A token for another client, or another sign-in, is refused.
	if body := finish(newBrowser(t, srv), map[string]any{"sub": "x", "email": "x@example.com", "email_verified": true, "aud": "someone-else"}); !strings.Contains(body, "did not work") {
		t.Fatalf("another client's token:\n%s", body)
	}
	if body := finish(newBrowser(t, srv), map[string]any{"sub": "x", "email": "x@example.com", "email_verified": true, "nonce": "stale"}); !strings.Contains(body, "did not work") {
		t.Fatalf("another sign-in's token:\n%s", body)
	}

	// An account that existed keeps its password: the provider is joined to
	// it once that password is given, and both ways in work from then on.
	bea2 := newBrowser(t, srv)
	code, body, h, _ = idp.through(t, bea2, map[string]any{"sub": "bea-1", "email": "bea@example.com", "email_verified": true})
	if code != http.StatusFound || !strings.HasPrefix(h.Get("Location"), "/signin/finish?") {
		t.Fatalf("an existing account: %d %s", code, h.Get("Location"))
	}
	join := h.Get("Location")
	if _, body, _ = bea2.get(join); !strings.Contains(body, "Give its password once") {
		t.Fatalf("the join form:\n%s", body)
	}
	if code, _, h := bea2.get("/me"); code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "/login") {
		t.Fatalf("signed in before giving the password: %d %s", code, h.Get("Location"))
	}
	if code, body, _ := bea2.post(join, url.Values{"_view": {"signin_join"}, "pw": {"not it"}}); code == http.StatusSeeOther || !strings.Contains(body, "not this account") {
		t.Fatalf("a wrong password: %d\n%s", code, extractAlert(body))
	}
	if code, body, _ := bea2.post(join, url.Values{"_view": {"signin_join"}, "pw": {"long enough pw"}}); code != http.StatusSeeOther {
		t.Fatalf("joining: %d\n%s", code, extractAlert(body))
	}
	if code, _, h := bea2.get("/me"); code != http.StatusSeeOther || strings.Contains(h.Get("Location"), "/login") {
		t.Fatalf("not signed in after joining: %d %s", code, h.Get("Location"))
	}
	if code, _, _ := newBrowser(t, srv).post("/login", url.Values{"_view": {"sign_in"}, "email": {"bea@example.com"}, "pw": {"long enough pw"}}); code != http.StatusSeeOther {
		t.Fatalf("the password no longer works: %d", code)
	}
	if code, _, h, _ := idp.through(t, newBrowser(t, srv), map[string]any{"sub": "bea-1", "email": "bea@example.com", "email_verified": true}); code != http.StatusFound || h.Get("Location") != "/" {
		t.Fatalf("the joined account, by the provider: %d %s", code, h.Get("Location"))
	}

	// The admin asks someone new to choose a password too: they sign up
	// with the provider's address, and from then on either way works.
	if code, body, _ := owner.post("/admin/sign-in", url.Values{"_view": {"signin_settings"}, "oidc": {"1"}, "oidc_label": {"Acme ID"},
		"oidc_issuer": {idp.srv.URL}, "oidc_client_id": {"client-1"}, "ask_password": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("saving: %d\n%s", code, extractAlert(body))
	}
	eve := newBrowser(t, srv)
	code, _, h, _ = idp.through(t, eve, map[string]any{"sub": "eve-1", "email": "eve@example.com", "email_verified": true, "name": "Eve"})
	if code != http.StatusFound || !strings.HasPrefix(h.Get("Location"), "/signin/finish?") {
		t.Fatalf("someone new, asked a password: %d %s", code, h.Get("Location"))
	}
	pick := h.Get("Location")
	if _, body, _ = eve.get(pick); !strings.Contains(body, "Choose a password for eve@example.com") || strings.Contains(body, `name="email"`) {
		t.Fatalf("the sign-up:\n%s", body)
	}
	if code, body, _ := eve.post(pick, url.Values{"_view": {"signin_new"}, "pw": {"eves own pw"}, "pw_confirm": {"eves own pw"}, "name": {"Eve"}}); code != http.StatusSeeOther {
		t.Fatalf("signing up: %d\n%s", code, extractAlert(body))
	}
	if code, _, _ := newBrowser(t, srv).post("/login", url.Values{"_view": {"sign_in"}, "email": {"eve@example.com"}, "pw": {"eves own pw"}}); code != http.StatusSeeOther {
		t.Fatalf("her password: %d", code)
	}
	if code, _, h, _ := idp.through(t, newBrowser(t, srv), map[string]any{"sub": "eve-1", "email": "eve@example.com", "email_verified": true}); code != http.StatusFound || h.Get("Location") != "/" {
		t.Fatalf("her provider: %d %s", code, h.Get("Location"))
	}

	// Switched off: no longer offered; the accounts stay.
	owner.post("/admin/sign-in", url.Values{"_view": {"signin_settings"}, "oidc_label": {"Acme ID"}, "oidc_issuer": {idp.srv.URL}, "oidc_client_id": {"client-1"}})
	if _, body, _ := newBrowser(t, srv).get("/login"); strings.Contains(body, "Continue with") {
		t.Fatalf("offered while switched off:\n%s", body)
	}
}

// What an owner set up on the handler's Sign-in page, kept as the settings
// of signin:<provider> (the secret sealed by the handler), is the signin
// package's record once a node starts; the old rows gone.
func TestSigninSettingsMoved(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	rf := filepath.Join(dir, "routing", "walkclub.yaml")
	rb, _ := os.ReadFile(rf)
	os.WriteFile(rf, []byte(strings.Replace(string(rb), "routes:", "  people: {type: signin}\nroutes:", 1)), 0o644)
	key := []byte("a-token-key-shared-by-the-nodes")
	a, srv := newServicesApp(t, dir, key)
	ctx := context.Background()
	sealed, err := seal(key, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range [][4]any{{"signin:oidc", "client_id", "client-1", 0}, {"signin:oidc", "client_secret", sealed, 1}, {"signin:oidc", "enabled", "1", 0},
		{"signin:oidc", "label", "Acme ID", 0}, {"signin:oidc", "issuer", "https://id.acme.example", 0}, {"signin:google", "enabled", "0", 0}} {
		if _, err := a.Reg.ExecSQL(ctx, "INSERT INTO dd_service_settings (listener, setting, value, secret) VALUES (?, ?, ?, ?)", row[0], row[1], row[2], row[3]); err != nil {
			t.Fatal(err)
		}
	}
	srv.Close()
	a.Close()
	a2, _ := newServicesApp(t, dir, key)
	rec, err := a2.Reg.Single(ctx, "DdSignin")
	if err != nil {
		t.Fatal(err)
	}
	if !rec.Bool("oidc") || rec.Bool("google") || rec.String("oidc_client_id") != "client-1" || rec.String("oidc_label") != "Acme ID" ||
		rec.String("oidc_issuer") != "https://id.acme.example" || rec.String("oidc_client_secret") == "" {
		t.Fatalf("moved: %v", rec.Values)
	}
	if s := a2.Reg.Settings("people"); s["oidc_client_secret"] != "s3cret" {
		t.Errorf("the listener does not open with the secret (client %q)", s["oidc_client_id"])
	}
	if left, _ := a2.Reg.MustClass("DdServiceSetting").ListSource(ctx, runtime.Query{}); len(left) != 0 {
		for _, r := range left {
			t.Errorf("an old row is there still: %v", r.Values["listener"])
		}
	}
}
