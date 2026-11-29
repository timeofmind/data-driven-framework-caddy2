package app

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-listeners/endpoint"
)

// The webhook address is public. A call the processor did not sign is
// dropped before anything is looked up, said in the log and answered 400;
// the processor's own is taken; and a caller that calls more than a
// processor does is answered 429 with nothing read.
func TestPayHookDropsWhatIsNotTheProcessors(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := checkoutFixture(t)
	f, _ := os.OpenFile(filepath.Join(dir, "routing", "pay.yaml"), os.O_APPEND|os.O_WRONLY, 0o644)
	f.WriteString(`      - {listener: pay, when: "status == 'approval_pending'", every: 1h, give: {action: check, provider: "{{.record.provider}}", provider_order_id: "{{.record.provider_order_id}}"}}` + "\n")
	f.Close()
	var logged bytes.Buffer
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("a-token-key-shared-by-the-nodes"), Logger: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelWarn}))}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	ctx := context.Background()
	admin := newBrowser(t, srv)
	admin.signup("admin@example.com", "Admin")
	const secret = "whsec_test_1"
	if code, body, _ := admin.post("/admin/checkout", url.Values{"op": {"service"}, "listener": {"pay"}, "s_mode": {"live"},
		"use_stripe": {"1"}, "s_stripe_secret_key": {"sk_test_x"}, "s_stripe_webhook_secret": {secret}}); code != http.StatusSeeOther {
		t.Fatalf("stripe live with its signing secret: %d %s", code, extractAlert(body))
	}
	members, pays := a.Reg.MustClass("Member"), a.Reg.MustClass("Payment")
	ann := members.New(map[string]any{"email": "ann@example.com", "pw": "longenough1", "name": "Ann"})
	if err := members.Save(ctx, ann); err != nil {
		t.Fatal(err)
	}
	// The processor itself is stood in for; a webhook is read by the real listener.
	var asked []string
	real := endpointOf[endpoint.Endpoint](t, a, "pay")
	stubListener(t, a, "pay", func(m *endpoint.Message) (endpoint.Reply, error) {
		asked = append(asked, m.Text("action"))
		switch m.Text("action") {
		case "hook":
			return endpoint.Try(real, ctx, m)
		case "check":
			return endpoint.Reply{"status": "approval_pending"}, nil
		}
		return endpoint.Reply{}, nil
	})
	waiting := pays.New(map[string]any{"member_id": ann.ID(), "amount_cents": int64(900), "status": "approval_pending", "provider": "stripe", "provider_order_id": "cs_named"})
	if err := pays.Save(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	asked = nil
	event := `{"type":"checkout.session.completed","data":{"object":{"id":"cs_named","object":"checkout.session"}}}`
	post := func(headers map[string]string) int {
		t.Helper()
		req, _ := http.NewRequest("POST", srv.URL+"/_dd/pay/hook/pay/stripe", strings.NewReader(event))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	sign := func(with string) string {
		now := time.Now().Unix()
		mac := hmac.New(sha256.New, []byte(with))
		fmt.Fprintf(mac, "%d.%s", now, event)
		return fmt.Sprintf("t=%d,v1=%s", now, hex.EncodeToString(mac.Sum(nil)))
	}
	// Not Stripe's: no signature, or one made with another secret.
	if code := post(nil); code != http.StatusBadRequest {
		t.Errorf("an unsigned call: %d", code)
	}
	if code := post(map[string]string{"Stripe-Signature": sign("whsec_someone_elses")}); code != http.StatusBadRequest {
		t.Errorf("a call signed with another secret: %d", code)
	}
	if got := strings.Join(asked, ","); got != "hook,hook" {
		t.Errorf("nothing is asked about for a dropped call: %s", got)
	}
	if n := strings.Count(logged.String(), "a call to the payment webhook address was dropped"); n != 2 || !strings.Contains(logged.String(), "provider=stripe") || strings.Contains(logged.String(), secret) {
		t.Errorf("each dropped call is said, without the secret: %d\n%s", n, logged.String())
	}
	// Stripe's own: taken, and the payment it names asked about.
	asked = nil
	if code := post(map[string]string{"Stripe-Signature": sign(secret)}); code != http.StatusOK {
		t.Errorf("Stripe's own call: %d", code)
	}
	if got := strings.Join(asked, ","); got != "hook,check" {
		t.Errorf("the payment the event names is asked about: %s", got)
	}
	// A caller that calls more than a processor does.
	was := payHookPerCaller
	payHookPerCaller = 5
	defer func() { payHookPerCaller = was }()
	asked = nil
	codes := map[int]int{}
	for i := 0; i < 12; i++ {
		codes[post(nil)]++
	}
	if codes[http.StatusTooManyRequests] < 7 || len(asked) > 5 {
		t.Errorf("past the limit nothing is read: %v, %d handed to the listener", codes, len(asked))
	}
	if !strings.Contains(logged.String(), "dropped: too many") {
		t.Error("too many calls from one caller is said")
	}
}
