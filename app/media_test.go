package app

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-listeners/imagefetch"
)

// fakeMedia is dd-media and the bucket's slot endpoint for the page's calls.
type fakeMedia struct {
	srv, bucket *httptest.Server
	slots       []map[string]any
	uploaded    [][]byte
	fields      []map[string]string
	completed   []string
	deleted     []string
	patched     []map[string]any
}

func newFakeMedia(t *testing.T) *fakeMedia {
	f := &fakeMedia{}
	f.bucket = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(64 << 20); err != nil {
			w.WriteHeader(400)
			return
		}
		got := map[string]string{}
		for k, v := range r.MultipartForm.Value {
			got[k] = v[0]
		}
		fh := r.MultipartForm.File["file"]
		if len(fh) != 1 {
			w.WriteHeader(400)
			return
		}
		fr, _ := fh[0].Open()
		b, _ := io.ReadAll(fr)
		f.uploaded = append(f.uploaded, b)
		f.fields = append(f.fields, got)
		w.WriteHeader(204)
	}))
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer dmt_node" {
			w.WriteHeader(401)
			io.WriteString(w, `{"error":{"code":"unauthorized","message":"unknown media token"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/uploads":
			var req map[string]any
			json.NewDecoder(r.Body).Decode(&req)
			f.slots = append(f.slots, req)
			w.WriteHeader(201)
			json.NewEncoder(w).Encode(map[string]any{"media_id": "med_t1", "status": "pending", "url": "https://media.test/apps/a/app_1/t1-logo.png",
				"upload": map[string]any{"method": "POST", "url": f.bucket.URL + "/", "fields": map[string]string{"key": "incoming/med_t1", "Content-Type": "image/png", "policy": "p"}}})
		case r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/complete"):
			f.completed = append(f.completed, r.URL.Path)
			json.NewEncoder(w).Encode(map[string]any{"media_id": "med_t1", "status": "ready", "url": "https://media.test/apps/a/app_1/t1-logo.png", "content_type": "image/png", "size": 9, "width": 1, "height": 1})
		case r.Method == "GET" && r.URL.Path == "/v1/media":
			json.NewEncoder(w).Encode(map[string]any{"media": []map[string]any{{"media_id": "med_t1", "url": "https://media.test/apps/a/app_1/t1-logo.png", "filename": "logo.png", "content_type": "image/png", "size": 9}},
				"usage": map[string]any{"files": 1, "bytes": 9, "max_files": 2000, "max_bytes": 5368709120}, "filter": r.URL.Query().Get("type")})
		case r.Method == "PATCH":
			var req map[string]any
			json.NewDecoder(r.Body).Decode(&req)
			f.patched = append(f.patched, req)
			json.NewEncoder(w).Encode(map[string]any{"media_id": "med_t1", "alt": req["alt"], "title": req["title"]})
		case r.Method == "DELETE":
			f.deleted = append(f.deleted, r.URL.Path)
			io.WriteString(w, `{"media_id":"med_t1","status":"deleted"}`)
		default:
			w.WriteHeader(404)
			io.WriteString(w, `{"error":{"code":"not_found","message":"no such file"}}`)
		}
	}))
	t.Cleanup(func() { f.srv.Close(); f.bucket.Close() })
	return f
}

var dataCSRF = regexp.MustCompile(`name="dd-csrf" content="([0-9a-f]{64})"`)

// call sends a JSON call with the browser's cookies and the CSRF header.
func (b *browser) call(method, path, body, csrf string, hdr map[string]string) (int, string) {
	b.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, _ := http.NewRequest(method, b.base+path, rd)
	if body != "" && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if csrf != "" {
		req.Header.Set("X-CSRF-Token", csrf)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := b.c.Do(req)
	if err != nil {
		b.t.Fatal(err)
	}
	defer resp.Body.Close()
	rb, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(rb)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// mediaApp is an app on a node the hosting gives a media library: the media
// package, its listener speaking to the fake dd-media.
func mediaApp(t *testing.T, f *fakeMedia) (*App, *httptest.Server) {
	t.Helper()
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	t.Setenv("DD_MEDIA_URL", f.srv.URL)
	t.Setenv("DD_MEDIA_TOKEN", "dmt_node")
	t.Setenv("DD_MEDIA_PUBLIC", "https://media.test")
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme")) // the built-in layout
	cfg := Config{AppDir: dir, Driver: "sqlite", DSN: filepath.Join(dir, "club.db"), Admins: []string{"admin@example.com"},
		TokenKey: []byte("0123456789abcdef0123456789abcdef"), Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Media: true}
	a, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	srv := serve(t, a)
	t.Cleanup(func() { srv.Close(); a.Close() })
	return a, srv
}

// until reads the record again until ok holds of it: about ten seconds.
func until(t *testing.T, b *browser, path string, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	var rec map[string]any
	for i := 0; i < 100; i++ {
		code, body := b.call("GET", path, "", "", nil)
		rec = map[string]any{}
		json.Unmarshal([]byte(body), &rec)
		if code == 200 && ok(rec) {
			return rec
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: never came: %v", path, rec)
	return nil
}

// The media package on a node with the library: its page in the admin
// area, the library's host in the pages' policy, and a file sent the way
// the page's script sends it — a record made through the records' API, its
// slot answered by the library, the file posted straight to the bucket (the
// node never sees it), the record told it is sent and then published.
func TestMediaPage(t *testing.T) {
	f := newFakeMedia(t)
	a, srv := mediaApp(t, f)
	if got := sortedAnchors(a.site.AdminSections()); !strings.Contains(strings.Join(got, "|"), "Media /admin/media") {
		t.Fatalf("sections %v", got)
	}
	b := newBrowser(t, srv)
	if code, _, h := b.get("/admin/media"); code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "/login") {
		t.Fatalf("a visitor is sent to sign in: %d %s", code, h.Get("Location"))
	}
	b.owner("admin@example.com", "Admin")
	code, body, h := b.get("/admin/media")
	if code != 200 || !strings.Contains(body, "data-dd-upload") || !strings.Contains(body, "/_dd/upload.") || !strings.Contains(body, `"resource":"/api/v1/dd-media-uploads"`) {
		t.Fatalf("page %d: %s", code, body[:min(len(body), 1500)])
	}
	if csp := h.Get("Content-Security-Policy"); !strings.Contains(csp, "https://media.test") || !strings.Contains(csp, "connect-src 'self' https://media.test") {
		t.Fatalf("csp %s", csp)
	}
	m := dataCSRF.FindStringSubmatch(body)
	if m == nil {
		t.Fatal("no CSRF token on the page")
	}
	csrf := m[1]

	code, body = b.call("POST", "/api/v1/dd-media-uploads", `{"filename":"logo.png","content_type":"image/png","size":9,"alt":"Our logo"}`, csrf, nil)
	if code != 201 {
		t.Fatalf("create %d %s", code, body)
	}
	var made struct{ ID int64 }
	json.Unmarshal([]byte(body), &made)
	path := "/api/v1/dd-media-uploads/" + strconv.FormatInt(made.ID, 10)
	rec := until(t, b, path, func(r map[string]any) bool { return r["lib_upload_url"] != nil })
	if rec["lib_status"] != "waiting" || f.slots[0]["login"] != "admin@example.com" || f.slots[0]["alt"] != "Our logo" {
		t.Fatalf("the slot: %v %v", rec, f.slots)
	}
	var fields map[string]string
	switch v := rec["lib_upload_fields"].(type) {
	case string:
		json.Unmarshal([]byte(v), &fields)
	case map[string]any:
		fields = map[string]string{}
		for k, x := range v {
			fields[k], _ = x.(string)
		}
	}
	if fields["key"] != "incoming/med_t1" {
		t.Fatalf("the slot's fields: %v", rec["lib_upload_fields"])
	}
	// the browser's post, straight to the bucket
	var form bytes.Buffer
	mw := multipart.NewWriter(&form)
	for k, v := range fields {
		mw.WriteField(k, v)
	}
	fw, _ := mw.CreateFormFile("file", "logo.png")
	fw.Write([]byte("PNG-bytes"))
	mw.Close()
	resp, err := http.Post(rec["lib_upload_url"].(string), mw.FormDataContentType(), &form)
	if err != nil || resp.StatusCode != 204 {
		t.Fatalf("the bucket: %v %v", resp, err)
	}
	resp.Body.Close()
	if code, body = b.call("PATCH", path, `{"uploaded":true}`, csrf, nil); code != 200 {
		t.Fatalf("done %d %s", code, body)
	}
	rec = until(t, b, path, func(r map[string]any) bool { return r["lib_published_at"] != nil })
	if rec["lib_url"] != "https://media.test/apps/a/app_1/t1-logo.png" || len(f.completed) != 1 {
		t.Fatalf("published: %v %v", rec, f.completed)
	}
	// a member's picture: theirs alone, a picture only
	b2 := newBrowser(t, srv)
	b2.signup("member@example.com", "Member")
	if code, _, _ = b2.get("/admin/media"); code != 403 {
		t.Fatalf("member page: %d", code)
	}
	_, mbody, _ := b2.get("/")
	mcsrf := dataCSRF.FindStringSubmatch(mbody)
	if mcsrf == nil {
		t.Fatal("no CSRF token for the member")
	}
	if code, body = b2.call("POST", "/api/v1/dd-media-uploads", `{"filename":"menu.pdf","content_type":"application/pdf","size":9}`, mcsrf[1], nil); code != 422 || !strings.Contains(body, "Only a picture") {
		t.Fatalf("a member's PDF: %d %s", code, body)
	}
	if code, body = b2.call("POST", "/api/v1/dd-media-uploads", `{"filename":"me.png","content_type":"image/png","size":9}`, mcsrf[1], nil); code != 201 {
		t.Fatalf("a member's picture: %d %s", code, body)
	}
	if code, _ = b2.call("GET", path, "", "", nil); code != 404 {
		t.Fatalf("another's upload: %d", code)
	}
	if code, _ = b2.call("GET", "/api/v1/dd-media-items", "", "", nil); code != 403 {
		t.Fatalf("the library is the admins': %d", code)
	}
}

// The library as dd-media lists it, kept as records: an admin's change to a
// file's alt text reaches dd-media, a file deleted is taken out there; a
// picture from an address is fetched by the package's imagefetch listener
// and handed to the library.
func TestMediaLibraryKept(t *testing.T) {
	f := newFakeMedia(t)
	a, srv := mediaApp(t, f)
	ctx := context.Background()
	a.Reg.AskDue(ctx, time.Now().Add(time.Hour)) // the library's list, due
	b := newBrowser(t, srv)
	b.owner("admin@example.com", "Admin")
	_, body, _ := b.get("/admin/media")
	csrf := dataCSRF.FindStringSubmatch(body)[1]
	code, body := b.call("GET", "/api/v1/dd-media-items", "", "", nil)
	var list struct {
		Data []map[string]any `json:"data"`
	}
	json.Unmarshal([]byte(body), &list)
	if code != 200 || len(list.Data) != 1 || list.Data[0]["media_id"] != "med_t1" || list.Data[0]["filename"] != "logo.png" {
		t.Fatalf("the library: %d %s", code, body)
	}
	item := "/api/v1/dd-media-items/" + strconv.FormatInt(int64(list.Data[0]["id"].(float64)), 10)
	if code, body = b.call("PATCH", item, `{"alt":"The club's logo"}`, csrf, nil); code != 200 {
		t.Fatalf("alt %d %s", code, body)
	}
	for i := 0; i < 100 && len(f.patched) == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if len(f.patched) != 1 || f.patched[0]["alt"] != "The club's logo" {
		t.Fatalf("the alt text to dd-media: %v", f.patched)
	}
	if code, _ = b.call("DELETE", item, "", csrf, nil); code != 204 {
		t.Fatalf("delete %d", code)
	}
	for i := 0; i < 100 && len(f.deleted) == 0; i++ {
		time.Sleep(50 * time.Millisecond)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "/v1/media/med_t1" {
		t.Fatalf("taken out of the library: %v", f.deleted)
	}

	// a picture from an address
	var pic bytes.Buffer
	png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 4, 3)))
	endpointOf[*imagefetch.Fetcher](t, a, "dd_imagefetch").Client = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"image/png"}}, Body: io.NopCloser(bytes.NewReader(pic.Bytes())), Request: r}, nil
	})}
	code, body = b.call("POST", "/api/v1/dd-media-fetches", `{"url":"https://pictures.example/tart.png","alt":"A lemon tart"}`, csrf, nil)
	if code != 201 {
		t.Fatalf("fetch %d %s", code, body)
	}
	var made struct{ ID int64 }
	json.Unmarshal([]byte(body), &made)
	rec := until(t, b, "/api/v1/dd-media-fetches/"+strconv.FormatInt(made.ID, 10), func(r map[string]any) bool { return r["lib_url"] != nil || r["lib_error"] != nil })
	if rec["lib_url"] != "https://media.test/apps/a/app_1/t1-logo.png" || len(f.uploaded) != 1 || !bytes.Equal(f.uploaded[0], pic.Bytes()) {
		t.Fatalf("the fetched picture in the library: %v (%d uploaded)", rec, len(f.uploaded))
	}
	if last := f.slots[len(f.slots)-1]; last["alt"] != "A lemon tart" || last["content_type"] != "image/png" {
		t.Fatalf("its slot: %v", last)
	}
}
