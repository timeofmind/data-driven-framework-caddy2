package app

import (
	"context"
	"encoding/json"
	"fmt"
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
)

// fakeZone is example.com's DNS behind Cloudflare's API.
type fakeZone struct {
	mu   sync.Mutex
	recs map[string]map[string]any
	next int
}

func (f *fakeZone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	reply := func(status int, result any) {
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]any{"success": status < 300, "result": result, "errors": []any{}})
	}
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(403)
		json.NewEncoder(w).Encode(map[string]any{"success": false, "errors": []any{map[string]any{"code": 9109, "message": "Invalid access token"}}})
		return
	}
	switch p := r.URL.Path; {
	case p == "/zones":
		if r.URL.Query().Get("name") == "example.com" {
			reply(200, []any{map[string]any{"id": "z1", "name": "example.com"}})
		} else {
			reply(200, []any{})
		}
	case p == "/zones/z1":
		reply(200, map[string]any{"id": "z1", "name": "example.com"})
	case p == "/zones/z1/dns_records" && r.Method == http.MethodGet:
		var out []any
		if r.URL.Query().Get("page") == "1" {
			for _, rec := range f.recs {
				out = append(out, rec)
			}
		}
		reply(200, out)
	case p == "/zones/z1/dns_records" && r.Method == http.MethodPost:
		var rec map[string]any
		json.NewDecoder(r.Body).Decode(&rec)
		f.next++
		rec["id"] = fmt.Sprintf("r%d", f.next)
		f.recs[rec["id"].(string)] = rec
		reply(200, rec)
	case strings.HasPrefix(p, "/zones/z1/dns_records/"):
		id := strings.TrimPrefix(p, "/zones/z1/dns_records/")
		if f.recs[id] == nil {
			reply(404, nil)
			return
		}
		if r.Method == http.MethodDelete {
			delete(f.recs, id)
			reply(200, map[string]any{"id": id})
			return
		}
		var rec map[string]any
		json.NewDecoder(r.Body).Decode(&rec)
		rec["id"] = id
		f.recs[id] = rec
		reply(200, rec)
	default:
		reply(404, nil)
	}
}

func (f *fakeZone) find(typ, name string) map[string]any {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.recs {
		if r["type"] == typ && r["name"] == name {
			return r
		}
	}
	return nil
}

// The dns package, taken by an app whose routing names a cloudflare listener:
// the DNS section is in the menu from the start, and until Cloudflare takes
// the zone's settings its page says how to set the domain up (the settings
// given on the service's page); then the records the app needs are put in
// place, the page shows the zone as Cloudflare holds it and changes it
// there, and a needed record an admin deleted is offered, not added back.
func TestDNSPage(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	f := &fakeZone{recs: map[string]map[string]any{
		"mx": {"id": "mx", "type": "MX", "name": "example.com", "content": "mail.example.com", "ttl": 1, "priority": 10},
	}}
	cf := httptest.NewServer(f)
	defer cf.Close()
	dir := servicesFixture(t, true)
	os.WriteFile(filepath.Join(dir, "routing", "dns.yaml"), []byte(fmt.Sprintf(`listeners:
  dns:
    type: cloudflare
    base_url: %s
    records: |
      TXT example.com. v=spf1 include:spf.mywahosting.com -all # Mail: SPF
      A example.com. 203.0.113.7 # The app's domain
`, cf.URL)), 0o644)
	a, srv := newServicesApp(t, dir, []byte("a-token-key-shared-by-the-nodes"))
	b := newBrowser(t, srv)
	b.owner("admin@example.com", "Admin")
	ctx := context.Background()
	turn := 0
	look := func() { // the package's asks, due: the zone looked at again
		turn++
		a.Reg.AskDue(ctx, time.Now().Add(time.Duration(turn)*time.Hour))
		time.Sleep(150 * time.Millisecond)
	}
	settings := a.Reg.MustClass("DdServiceSetting")
	setting := func(name string) *runtime.Record {
		for i := 0; i < 100; i++ {
			if rows, _ := settings.List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("listener", "dns"), runtime.Eq("setting", name)}}); len(rows) > 0 {
				return rows[0]
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("no setting %s on Service Configuration", name)
		return nil
	}
	look()
	if !a.adminSectionShown("/admin/dns") || !strings.Contains(strings.Join(sortedAnchors(a.site.AdminSections()), "|"), "DNS /admin/dns") {
		t.Error("the DNS section is in the menu before the token works: its page is where the zone is set up")
	}
	_, body, _ := b.get("/admin/dns")
	for _, want := range []string{"Set up DNS at Cloudflare", "Edit zone DNS", "/admin/services/dns"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page of a zone not set up lacks %q:\n%s", want, body)
		}
	}

	// the zone's settings, given on the service's page: a token Cloudflare
	// refuses is said on the DNS page; one it takes opens the zone
	zone := setting("zone")
	zone.Values["value"] = "example.com"
	if err := settings.Save(ctx, zone); err != nil {
		t.Fatal(err)
	}
	token := setting("api_token")
	token.Values["secret_value"] = "wrong"
	if err := settings.Save(ctx, token); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond) // the listener reopens with them
	look()
	if _, body, _ = b.get("/admin/dns"); !strings.Contains(body, "Cloudflare does not take the token") || f.find("TXT", "example.com") != nil {
		t.Fatalf("a token Cloudflare refuses:\n%s", body)
	}
	token = setting("api_token")
	token.Values["secret_value"] = "tok"
	if err := settings.Save(ctx, token); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	look()
	look() // the needs as they stand after
	if f.find("TXT", "example.com") == nil || f.find("A", "example.com") == nil {
		t.Fatalf("the needed records are put in place once the token works: %v", f.recs)
	}
	_, body, _ = b.get("/admin/dns")
	if strings.Contains(body, "Cloudflare does not take the token") || strings.Contains(body, "Set up DNS at Cloudflare") {
		t.Errorf("a zone that works is set up:\n%s", body)
	}
	for _, want := range []string{"mail.example.com", "203.0.113.7", "Mail: SPF", "in place"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}

	// an admin deletes the SPF: it is not added back, but offered
	record := func(typ, name string) *runtime.Record {
		for i := 0; i < 100; i++ {
			rows, _ := a.Reg.MustClass("DdDnsRecord").List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("type", typ), runtime.Eq("name", name)}})
			for _, r := range rows {
				if !r.Bool("remove") {
					return r
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		t.Fatalf("no record %s %s", typ, name)
		return nil
	}
	spf := record("TXT", "example.com")
	if code, body, _ := b.post(fmt.Sprintf("/admin/dns/records/%d", spf.ID()), url.Values{"_view": {"dns_record_delete"}}); code != http.StatusSeeOther {
		t.Fatalf("delete: %d\n%s", code, extractAlert(body))
	}
	for i := 0; i < 100 && f.find("TXT", "example.com") != nil; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	look()
	look()
	if f.find("TXT", "example.com") != nil {
		all, _ := a.Reg.MustClass("DdDnsNeed").List(ctx, runtime.Query{})
		for _, n := range all {
			t.Logf("need %v", n.Values)
		}
		t.Fatal("a needed record an admin deleted is not added back")
	}
	needs, _ := a.Reg.MustClass("DdDnsNeed").List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("type", "TXT")}})
	if len(needs) != 1 || needs[0].String("state") != "missing" || !needs[0].Bool("seen") {
		t.Fatalf("the deleted record's need: %v", needs)
	}
	if _, body, _ = b.get(fmt.Sprintf("/admin/dns/needs/%d", needs[0].ID())); !strings.Contains(body, "Put it in place at Cloudflare") {
		t.Errorf("the deleted record is offered:\n%s", body)
	}
	if code, body, _ := b.post(fmt.Sprintf("/admin/dns/needs/%d", needs[0].ID()), url.Values{"_view": {"dns_need_put_back"}}); code != http.StatusSeeOther {
		t.Fatalf("put back: %d\n%s", code, extractAlert(body))
	}
	for i := 0; i < 100 && f.find("TXT", "example.com") == nil; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if f.find("TXT", "example.com") == nil {
		t.Error("put back on the page")
	}

	// add and edit a record at Cloudflare
	if code, body, _ := b.post("/admin/dns", url.Values{"_view": {"dns_add"}, "type": {"CNAME"}, "name": {"www"}, "content": {"example.com"}, "proxied": {"1"}}); code != http.StatusSeeOther {
		t.Fatalf("add: %d\n%s", code, extractAlert(body))
	}
	var www map[string]any
	for i := 0; i < 100 && www == nil; i++ {
		www = f.find("CNAME", "www.example.com")
		time.Sleep(20 * time.Millisecond)
	}
	if www == nil || www["proxied"] != true {
		t.Fatalf("added: %v", f.recs)
	}
	mine := record("CNAME", "www")
	for i := 0; i < 100 && mine.String("record_id") == ""; i++ {
		time.Sleep(20 * time.Millisecond)
		mine = record("CNAME", "www")
	}
	if mine.String("record_id") != www["id"] || mine.String("status") != "saved" {
		t.Fatalf("the record keeps Cloudflare's id: %v", mine.Values)
	}
	if code, body, _ := b.post(fmt.Sprintf("/admin/dns/records/%d", mine.ID()), url.Values{"_view": {"dns_record_edit"}, "type": {"CNAME"}, "name": {"www"}, "content": {"other.example.com"}}); code != http.StatusSeeOther {
		t.Fatalf("save: %d\n%s", code, extractAlert(body))
	}
	for i := 0; i < 100 && f.find("CNAME", "www.example.com")["content"] != "other.example.com"; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if got := f.find("CNAME", "www.example.com"); got["content"] != "other.example.com" || got["proxied"] != false || len(f.recs) != 4 {
		t.Errorf("saved: %v (%d records)", got, len(f.recs))
	}
}
