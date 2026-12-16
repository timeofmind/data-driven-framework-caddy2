// Package datadriven is a Caddy v2 HTTP handler that runs a data-driven
// application. The handler is app-agnostic: an application is a directory —
// its app.yaml manifest, its data model and its page files (both
// data-driven-framework-go YAML) and its theme — and the handler serves its
// pages, accounts, a JSON API, calendar feeds and file uploads from it.
//
//	example.com {
//		datadriven {
//			app           /srv/myapp
//			database_file mysql /etc/myapp/database.dsn
//		}
//	}
package datadriven

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/caddyserver/caddy/v2"
	"github.com/caddyserver/caddy/v2/caddyconfig/caddyfile"
	"github.com/caddyserver/caddy/v2/caddyconfig/httpcaddyfile"
	"github.com/caddyserver/caddy/v2/modules/caddyhttp"

	"github.com/timeofmind/data-driven-framework-caddy2/app"
	"github.com/timeofmind/data-driven-framework-go/cluster"
	"github.com/timeofmind/data-driven-framework-go/host"
)

func init() {
	caddy.RegisterModule(Handler{})
	httpcaddyfile.RegisterHandlerDirective("datadriven", parseCaddyfile)
	httpcaddyfile.RegisterDirectiveOrder("datadriven", httpcaddyfile.Before, "respond")
}

// Handler is the http.handlers.datadriven module.
type Handler struct {
	// App is the application directory (app.yaml, schema files, theme).
	App string `json:"app"`
	// Driver is "mysql" (MySQL/MariaDB) or "sqlite".
	Driver string `json:"driver,omitempty"`
	// DSN is the database DSN; DSNFile reads it from a file (preferred for secrets).
	DSN     string `json:"dsn,omitempty"`
	DSNFile string `json:"dsn_file,omitempty"`
	// BasePath mounts the app below a path prefix ("" = site root).
	BasePath string `json:"base_path,omitempty"`
	// Admins are login values (e.g. emails) with full access.
	Admins []string `json:"admins,omitempty"`
	// SecureCookies marks cookies Secure (default true; off only for plain-HTTP testing).
	SecureCookies *bool          `json:"secure_cookies,omitempty"`
	SessionTTL    caddy.Duration `json:"session_ttl,omitempty"`
	// UploadDir keeps original uploaded files; MaxUploadBytes limits each file.
	UploadDir      string `json:"upload_dir,omitempty"`
	MaxUploadBytes int64  `json:"max_upload_bytes,omitempty"`
	// TokenKeyFile holds the key that signs fetch tokens (hex or raw; the
	// same file on every node of a cluster).
	TokenKeyFile string `json:"token_key_file,omitempty"`
	// View switches the data view layer off ("off").
	View string `json:"view,omitempty"`
	// Timers switches the firing of the model's timed triggers off ("off")
	// on this node; on by default (the cluster's leader fires them).
	Timers string `json:"timers,omitempty"`
	// ChangeLog is the directory of the change log (saves are safe once on
	// disk; destinations catch up from it).
	ChangeLog string `json:"change_log,omitempty"`
	// ChangeLogMemory and ChangeLogDisk are the most the change log may
	// hold for this app (bytes; 0: the defaults, 16 MB and 1 GB): in
	// memory, of changes waiting for a destination, before they are kept on
	// disk alone; on disk, of the log and what waits beside it, before
	// saves are refused.
	ChangeLogMemory int64 `json:"change_log_memory,omitempty"`
	ChangeLogDisk   int64 `json:"change_log_disk,omitempty"`
	// BaseURL is the site's public URL, for links in mail.
	BaseURL string `json:"base_url,omitempty"`
	// BotDefence is the edge's bot-defence solver script (/siteprotect/hashcash.js)
	// when the app is served behind an edge that challenges writes from visitors
	// it has not verified: every page asks for it, and the admin area has the Bot
	// Protection page. Empty: no such edge.
	BotDefence string `json:"bot_defence,omitempty"`
	// BotDefenceHeader and BotDefenceValue are how that edge answers a write it
	// has challenged in place of passing it on: the header, and what it says
	// (the hosting's hashcash, when neither is given: X-SiteProtect, challenge).
	BotDefenceHeader string `json:"bot_defence_header,omitempty"`
	BotDefenceValue  string `json:"bot_defence_value,omitempty"`
	// Staging marks the node a staging copy (a preview of a live app, on a
	// copy of its data): it never reaches what the live app reaches — mail,
	// a mailbox, DNS, the app builder are held, payments run in test mode —
	// and every page shows a banner saying so. Its value is the live site's
	// address, the banner's link ("on": none).
	Staging string `json:"staging,omitempty"`
	// FramedBy are the origins whose pages may show the app in a frame (a
	// preview inside the app builder): the pages' frame-ancestors names them,
	// the cookies are SameSite=None, Secure and Partitioned whatever
	// secure_cookies says (a browser sends a framed site no other), and every
	// page tells its parent where it is and answers its asking what is on the
	// screen, or to click or type: origins trusted with whatever the viewer
	// can see and do. Empty: no page may frame the app.
	FramedBy []string `json:"framed_by,omitempty"`
	// UML serves the app's UML diagrams at this path; UMLAdmins limits
	// them to admins. <path>/index.json answers them all as Mermaid
	// text in one document, for a tool that draws them itself.
	UML       string `json:"uml,omitempty"`
	UMLAdmins bool   `json:"uml_admins,omitempty"`
	// Cluster joins this node to the others (see host.ClusterConfig).
	Cluster *host.ClusterConfig `json:"cluster,omitempty"`

	app *app.App
}

// CaddyModule returns the Caddy module information.
func (Handler) CaddyModule() caddy.ModuleInfo {
	return caddy.ModuleInfo{
		ID:  "http.handlers.datadriven",
		New: func() caddy.Module { return new(Handler) },
	}
}

// Provision loads the application and connects to the database.
func (h *Handler) Provision(ctx caddy.Context) error {
	dsn := h.DSN
	if h.DSNFile != "" {
		b, err := os.ReadFile(h.DSNFile)
		if err != nil {
			return fmt.Errorf("datadriven: dsn_file: %w", err)
		}
		dsn = strings.TrimSpace(string(b))
	}
	var key []byte
	if h.TokenKeyFile != "" {
		b, err := os.ReadFile(h.TokenKeyFile)
		if err != nil {
			return fmt.Errorf("datadriven: token_key_file: %w", err)
		}
		key = []byte(strings.TrimSpace(string(b)))
	}
	cfg := app.Config{
		TokenKey:         key,
		NoView:           h.View == "off",
		NoTimers:         h.Timers == "off",
		LogDir:           h.ChangeLog,
		LogMemory:        h.ChangeLogMemory,
		LogDisk:          h.ChangeLogDisk,
		BaseURL:          h.BaseURL,
		BotDefence:       h.BotDefence,
		BotDefenceHeader: h.BotDefenceHeader, BotDefenceValue: h.BotDefenceValue,
		Staging:        h.Staging,
		UMLPath:        h.UML,
		UMLAdmins:      h.UMLAdmins,
		Cluster:        h.Cluster,
		AppDir:         h.App,
		Driver:         h.Driver,
		DSN:            caddy.NewReplacer().ReplaceKnown(dsn, ""),
		BasePath:       h.BasePath,
		Admins:         h.Admins,
		SecureCookies:  h.SecureCookies == nil || *h.SecureCookies,
		FramedBy:       h.FramedBy,
		SessionTTL:     time.Duration(h.SessionTTL),
		UploadDir:      h.UploadDir,
		MaxUploadBytes: h.MaxUploadBytes,
		MediaURL:       os.Getenv("DD_MEDIA_URL"),
		MediaToken:     os.Getenv("DD_MEDIA_TOKEN"),
		MediaPublic:    os.Getenv("DD_MEDIA_PUBLIC"),
		GoogleClientID: os.Getenv("DD_GOOGLE_CLIENT_ID"), GoogleClientSecret: os.Getenv("DD_GOOGLE_CLIENT_SECRET"),
		GoogleRedirect: os.Getenv("DD_GOOGLE_REDIRECT"), GoogleRelayKey: os.Getenv("DD_GOOGLE_RELAY_KEY"),
		Logger: ctx.Slogger(),
		ClientIP: func(r *http.Request) string {
			if v, ok := caddyhttp.GetVar(r.Context(), caddyhttp.ClientIPVarKey).(string); ok {
				return v
			}
			return ""
		},
	}
	pctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	a, err := app.New(pctx, cfg)
	if err != nil {
		return err
	}
	h.app = a
	return nil
}

// Validate checks the configuration.
func (h *Handler) Validate() error {
	if h.App == "" {
		return fmt.Errorf("datadriven: app directory is required")
	}
	if h.DSN == "" && h.DSNFile == "" {
		return fmt.Errorf("datadriven: database is required")
	}
	return nil
}

// Cleanup closes the database when the config is unloaded.
func (h *Handler) Cleanup() error {
	if h.app != nil {
		return h.app.Close()
	}
	return nil
}

// ServeHTTP serves the application's paths and passes everything else on.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request, next caddyhttp.Handler) error {
	if h.app.Handle(w, r) {
		return nil
	}
	return next.ServeHTTP(w, r)
}

// UnmarshalCaddyfile parses:
//
//	datadriven [<base_path>] {
//		app <directory>
//		base_path <path>
//		database <mysql|sqlite> <dsn>
//		database_file <mysql|sqlite> <path-to-file-holding-dsn>
//		admin <login...>
//		secure_cookies on|off
//		session_ttl <duration>
//		uploads <dir> [<max size per file, e.g. 25MB>]
//		token_key_file <path>
//		view on|off
//		change_log <dir> [<most held in memory, e.g. 16MB> [<most on disk, e.g. 1GB>]]
//		base_url <url>
//		uml <path> [admins]
//		cluster { self <name>; listen <addr>; node <name> <addr>...; certs <dir>; replicas <n> }
//	}
func (h *Handler) UnmarshalCaddyfile(d *caddyfile.Dispenser) error {
	d.Next() // directive name
	if d.NextArg() {
		h.BasePath = d.Val()
	}
	for d.NextBlock(0) {
		switch d.Val() {
		case "app":
			if !d.AllArgs(&h.App) {
				return d.ArgErr()
			}
		case "base_path":
			// The mount point: paths outside it are left to the next handler.
			// (A leading /path argument would be taken by Caddy as a matcher.)
			if !d.AllArgs(&h.BasePath) {
				return d.ArgErr()
			}
		case "database", "database_file":
			which := d.Val() // before the arguments move the cursor
			args := d.RemainingArgs()
			if len(args) != 2 {
				return d.ArgErr()
			}
			h.Driver = args[0]
			if which == "database" {
				h.DSN = args[1]
			} else {
				h.DSNFile = args[1]
			}
		case "admin", "admins":
			h.Admins = append(h.Admins, d.RemainingArgs()...)
		case "secure_cookies":
			if !d.NextArg() {
				return d.ArgErr()
			}
			v := d.Val() == "on"
			if !v && d.Val() != "off" {
				return d.Errf("secure_cookies: expected on or off, got %q", d.Val())
			}
			h.SecureCookies = &v
		case "session_ttl":
			if !d.NextArg() {
				return d.ArgErr()
			}
			dur, err := caddy.ParseDuration(d.Val())
			if err != nil {
				return d.Errf("session_ttl: %v", err)
			}
			h.SessionTTL = caddy.Duration(dur)
		case "token_key_file":
			if !d.AllArgs(&h.TokenKeyFile) {
				return d.ArgErr()
			}
		case "change_log":
			args := d.RemainingArgs()
			if len(args) < 1 || len(args) > 3 {
				return d.ArgErr()
			}
			h.ChangeLog = args[0]
			for i, into := range []*int64{&h.ChangeLogMemory, &h.ChangeLogDisk} {
				if len(args) > i+1 {
					n, err := parseSize(args[i+1])
					if err != nil {
						return d.Errf("change_log: %v", err)
					}
					*into = n
				}
			}
		case "cluster":
			c := &host.ClusterConfig{}
			for nesting := d.Nesting(); d.NextBlock(nesting); {
				switch d.Val() {
				case "self":
					if !d.AllArgs(&c.Self) {
						return d.ArgErr()
					}
				case "listen":
					if !d.AllArgs(&c.Listen) {
						return d.ArgErr()
					}
				case "node":
					var n, addr string
					if !d.AllArgs(&n, &addr) {
						return d.ArgErr()
					}
					c.Nodes = append(c.Nodes, cluster.Member{Name: n, Addr: addr})
				case "certs":
					if !d.AllArgs(&c.CertsDir) {
						return d.ArgErr()
					}
				case "replicas":
					var n string
					if !d.AllArgs(&n) {
						return d.ArgErr()
					}
					fmt.Sscan(n, &c.Replicas)
				default:
					return d.Errf("cluster: unknown setting %q", d.Val())
				}
			}
			if c.Self == "" || c.Listen == "" || len(c.Nodes) == 0 || c.CertsDir == "" {
				return d.Err("cluster: self, listen, node and certs are required")
			}
			h.Cluster = c
		case "uml":
			args := d.RemainingArgs()
			if len(args) < 1 || len(args) > 2 || (len(args) == 2 && args[1] != "admins") {
				return d.ArgErr()
			}
			h.UML = args[0]
			h.UMLAdmins = len(args) == 2
		case "base_url":
			if !d.AllArgs(&h.BaseURL) {
				return d.ArgErr()
			}
		case "bot_defence":
			// bot_defence <solver> [<header> [<value>]]
			args := d.RemainingArgs()
			if len(args) < 1 || len(args) > 3 {
				return d.ArgErr()
			}
			h.BotDefence = args[0]
			if !strings.HasPrefix(h.BotDefence, "/") {
				return d.Errf("bot_defence: the solver script's path, starting with / (/siteprotect/hashcash.js)")
			}
			// how the edge marks a write it challenged, when it is not the hosting's
			// hashcash's way (app.challengeMark)
			if len(args) > 1 {
				h.BotDefenceHeader = args[1]
			}
			if len(args) > 2 {
				h.BotDefenceValue = args[2]
			}
		case "staging":
			if !d.AllArgs(&h.Staging) {
				return d.Errf("staging: the live site's address (https://example.org), or on")
			}
			if h.Staging != "on" && !strings.HasPrefix(h.Staging, "https://") && !strings.HasPrefix(h.Staging, "http://") {
				return d.Errf("staging: the live site's address (https://example.org), or on")
			}
		case "framed_by":
			args := d.RemainingArgs()
			if len(args) == 0 {
				return d.Errf("framed_by: the origins whose pages may show the app in a frame (https://example.org, https://*.example.org)")
			}
			for _, o := range args {
				if strings.ContainsAny(o, "\"';, ") || !(strings.HasPrefix(o, "https://") || strings.HasPrefix(o, "http://")) {
					return d.Errf("framed_by: %q is not an origin (https://host or https://*.host)", o)
				}
			}
			h.FramedBy = append(h.FramedBy, args...)
		case "view":
			if !d.NextArg() {
				return d.ArgErr()
			}
			if d.Val() != "on" && d.Val() != "off" {
				return d.Errf("view: expected on or off, got %q", d.Val())
			}
			h.View = d.Val()
		case "timers":
			if !d.NextArg() {
				return d.ArgErr()
			}
			if d.Val() != "on" && d.Val() != "off" {
				return d.Errf("timers: expected on or off, got %q", d.Val())
			}
			h.Timers = d.Val()
		case "uploads":
			args := d.RemainingArgs()
			if len(args) < 1 || len(args) > 2 {
				return d.ArgErr()
			}
			h.UploadDir = args[0]
			if len(args) == 2 {
				n, err := parseSize(args[1])
				if err != nil {
					return d.Errf("uploads: %v", err)
				}
				h.MaxUploadBytes = n
			}
		default:
			return d.Errf("unrecognized datadriven option %q (application settings belong in the app's app.yaml)", d.Val())
		}
	}
	return nil
}

func parseSize(s string) (int64, error) {
	u := strings.ToUpper(strings.TrimSpace(s))
	mult := int64(1)
	for _, suf := range []struct {
		s string
		m int64
	}{{"GB", 1 << 30}, {"MB", 1 << 20}, {"KB", 1 << 10}, {"B", 1}} {
		if strings.HasSuffix(u, suf.s) {
			u, mult = strings.TrimSuffix(u, suf.s), suf.m
			break
		}
	}
	n, err := strconv.ParseInt(strings.TrimSpace(u), 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	return n * mult, nil
}

func parseCaddyfile(h httpcaddyfile.Helper) (caddyhttp.MiddlewareHandler, error) {
	var m Handler
	err := m.UnmarshalCaddyfile(h.Dispenser)
	return &m, err
}

// Interface guards
var (
	_ caddy.Provisioner           = (*Handler)(nil)
	_ caddy.Validator             = (*Handler)(nil)
	_ caddy.CleanerUpper          = (*Handler)(nil)
	_ caddyhttp.MiddlewareHandler = (*Handler)(nil)
	_ caddyfile.Unmarshaler       = (*Handler)(nil)
)
