package datadriven

import (
	"testing"

	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
)

// The database directive gives the DSN itself; database_file names a file
// holding it.
func TestCaddyfileDatabase(t *testing.T) {
	for src, want := range map[string]Handler{
		"datadriven {\n app /a\n base_path /chess\n database sqlite /var/lib/chess/chess.db\n}": {BasePath: "/chess", App: "/a", Driver: "sqlite", DSN: "/var/lib/chess/chess.db"},
		"datadriven {\n app /a\n database_file mysql /etc/app/database.dsn\n}":                  {App: "/a", Driver: "mysql", DSNFile: "/etc/app/database.dsn"},
	} {
		var h Handler
		if err := h.UnmarshalCaddyfile(caddyfile.NewTestDispenser(src)); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if h.BasePath != want.BasePath || h.App != want.App || h.Driver != want.Driver || h.DSN != want.DSN || h.DSNFile != want.DSNFile {
			t.Errorf("%s:\n got %+v\nwant %+v", src, h, want)
		}
	}
}

// change_log names the log's directory and, after it, the most the log may
// hold for the app: in memory, then on disk. Left out, the defaults stand.
func TestCaddyfileChangeLog(t *testing.T) {
	for src, want := range map[string][2]int64{
		"datadriven {\n app /srv/a\n change_log /var/lib/dd/a\n}":          {0, 0},
		"datadriven {\n app /srv/a\n change_log /var/lib/dd/a 8MB\n}":      {8 << 20, 0},
		"datadriven {\n app /srv/a\n change_log /var/lib/dd/a 64MB 4GB\n}": {64 << 20, 4 << 30},
	} {
		h := &Handler{}
		if err := h.UnmarshalCaddyfile(caddyfile.NewTestDispenser(src)); err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		if h.ChangeLog != "/var/lib/dd/a" || h.ChangeLogMemory != want[0] || h.ChangeLogDisk != want[1] {
			t.Errorf("%s: %s, %d in memory, %d on disk", src, h.ChangeLog, h.ChangeLogMemory, h.ChangeLogDisk)
		}
	}
	h := &Handler{}
	if err := h.UnmarshalCaddyfile(caddyfile.NewTestDispenser("datadriven {\n app /srv/a\n change_log /var/lib/dd/a lots\n}")); err == nil {
		t.Error("a size that is not one is refused")
	}
}

// framed_by names the origins whose pages may show the app in a frame.
func TestCaddyfileFramedBy(t *testing.T) {
	h := &Handler{}
	if err := h.UnmarshalCaddyfile(caddyfile.NewTestDispenser("datadriven {\n app /srv/a\n framed_by https://*.example.org https://example.org\n}")); err != nil {
		t.Fatal(err)
	}
	if len(h.FramedBy) != 2 || h.FramedBy[0] != "https://*.example.org" || h.FramedBy[1] != "https://example.org" {
		t.Errorf("framed_by: %v", h.FramedBy)
	}
	for _, bad := range []string{"framed_by", "framed_by example.org", "framed_by \"https://a.example; script-src *\""} {
		if err := (&Handler{}).UnmarshalCaddyfile(caddyfile.NewTestDispenser("datadriven {\n app /srv/a\n " + bad + "\n}")); err == nil {
			t.Errorf("%s: taken", bad)
		}
	}
}
