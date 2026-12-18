// Package app hosts one data-driven application on the framework: it
// loads the app with the packages this hosting gives it, opens its node, and
// mounts the framework's server (host.Serve), which answers every request.
// It registers the listener types the hosting offers (blank imports) and
// moves an older app's stored settings into the packages' records. Nothing
// of an app's features is here.
//
// The Caddy module in the parent package wraps it, and tests drive it with
// httptest.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/timeofmind/data-driven-framework-go/host"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"

	_ "github.com/timeofmind/data-driven-framework-listeners/appbuilder"
	_ "github.com/timeofmind/data-driven-framework-listeners/appdocs"
	_ "github.com/timeofmind/data-driven-framework-listeners/cloudflare"
	_ "github.com/timeofmind/data-driven-framework-listeners/diskredundancy"
	_ "github.com/timeofmind/data-driven-framework-listeners/elasticsearch"
	_ "github.com/timeofmind/data-driven-framework-listeners/google"
	_ "github.com/timeofmind/data-driven-framework-listeners/httpget"
	_ "github.com/timeofmind/data-driven-framework-listeners/image"
	_ "github.com/timeofmind/data-driven-framework-listeners/imagefetch"
	_ "github.com/timeofmind/data-driven-framework-listeners/imap"
	_ "github.com/timeofmind/data-driven-framework-listeners/importer"
	_ "github.com/timeofmind/data-driven-framework-listeners/llm"
	_ "github.com/timeofmind/data-driven-framework-listeners/mail"
	_ "github.com/timeofmind/data-driven-framework-listeners/mailservice"
	_ "github.com/timeofmind/data-driven-framework-listeners/media"
	_ "github.com/timeofmind/data-driven-framework-listeners/meilisearch"
	_ "github.com/timeofmind/data-driven-framework-listeners/openapi"
	_ "github.com/timeofmind/data-driven-framework-listeners/payment"
	_ "github.com/timeofmind/data-driven-framework-listeners/reserved"
	_ "github.com/timeofmind/data-driven-framework-listeners/shipping"
	_ "github.com/timeofmind/data-driven-framework-listeners/signin"
)

// Config configures an App. Everything about the application itself comes
// from its directory (AppDir: app.yaml, model, pages, theme); the rest is
// deployment.
type Config struct {
	AppDir string
	Driver string // mysql | sqlite
	DSN    string

	BasePath string   // mount point, e.g. "" or "/app"
	Admins   []string // login values (e.g. emails) granted admin rights

	SecureCookies bool
	SessionTTL    time.Duration

	MaxUploadBytes int64 // the largest file an upload takes (0: 25 MB)

	// TokenKey signs the fetch tokens forms carry (the same on every node
	// of a cluster); empty: a random key for this process, so tokens
	// expire at a restart (the browser then loads the page again).
	TokenKey []byte
	// NoView runs without the data view layer (reads go to the source).
	NoView bool
	// NoTimers keeps this node from firing the model's timed triggers.
	NoTimers bool
	// LogDir, when set, keeps the change log there: a save is safe once on
	// disk, and the destinations catch up from it.
	LogDir string
	// LogMemory and LogDisk are the most the change log may hold for this
	// app, in bytes (0: 16 MB and 1 GB). Many apps share a server, and when
	// a database is away all of them hold what waits for it at once: in
	// memory up to LogMemory (past it, on disk alone), on disk up to
	// LogDisk (past it saves are refused, and said so; a quarter of it is
	// logged as an error first).
	LogMemory, LogDisk int64
	// BaseURL is the site's public URL, for links in mail.
	BaseURL string
	// BotDefence is the edge's bot-defence solver script (bot_defence): on
	// every page, with the Bot Protection admin page (protection.go).
	BotDefence string
	// BotDefenceHeader and BotDefenceValue: the header by which that edge marks a
	// write it challenged, and what it says there (X-SiteProtect, challenge).
	BotDefenceHeader, BotDefenceValue string
	// Staging marks the node a staging copy (staging): its listeners as
	// layer.Staging says, no DNS kept, a banner on every page. The live
	// site's address, the banner's link, or "on".
	Staging string
	// FramedBy are the origins whose pages may show the app in a frame
	// (framed_by: https://*.example.com, https://example.com — a preview
	// inside the app builder). The pages' policy names them where it would
	// say none; the cookies are set as a browser asks of a framed site
	// (SameSite=None, Secure and Partitioned: without that it sends none,
	// so no form passes its CSRF check and no session holds); and every
	// page tells its parent where it is and answers its asking what is on
	// the screen, or to click or type (the framework's frame.js): the
	// origins are trusted with whatever the viewer can see and do. Empty:
	// no page may frame the app, and its cookies are SameSite=Lax.
	FramedBy []string
	// Cluster, when set, joins this node to the others (needs LogDir).
	Cluster *host.ClusterConfig

	// Media: the hosting gives the app its media library (the node has a
	// media token, DD_MEDIA_TOKEN): the app takes the media package, whose
	// listener and pages' policy read the node's environment themselves.
	Media bool

	// ClientIP returns the client address for rate limiting; defaults to RemoteAddr.
	ClientIP func(*http.Request) string
	Logger   *slog.Logger
}

// App hosts one application.
type App struct {
	cfg   Config
	Model *model.Model
	Reg   *runtime.Registry
	Pages *ux.Site
	log   *slog.Logger
	node  *host.Node
	srv   *host.Server
}

// New loads the model and pages, connects, brings the database up to date
// (never dropping anything) and prepares the pages' templates.
func New(ctx context.Context, cfg Config) (*App, error) {
	if cfg.AppDir == "" {
		return nil, errors.New("datadriven: app directory is required")
	}
	cfg.BasePath = strings.TrimRight(cfg.BasePath, "/")
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	// The app with the framework's packages it takes — and those this
	// hosting gives it: Bot Protection behind the edge's bot defence — and the
	// classes the server still keeps of its own.
	man0, err := host.LoadManifest(cfg.AppDir)
	if err != nil {
		return nil, err
	}
	if cfg.BotDefence != "" {
		man0.Take("bot_protection")
	}
	if cfg.Media {
		man0.Take("media")
	}
	man0.Staging = cfg.Staging != "" // the packages' fact: DNS in the menu once a zone is reached
	if cfg.Staging == "" {
		// Stats → Google, every live app's: a preview has no tag, no page and
		// asks Google nothing
		man0.Take("google")
	}
	loaded, err := man0.Load()
	if err != nil {
		return nil, err
	}
	rt, err := loaded.Routing(true)
	if err != nil {
		return nil, fmt.Errorf("datadriven: database: %w", err)
	}
	node, err := host.OpenNode(ctx, loaded, rt, host.NodeOptions{Driver: cfg.Driver, DSN: cfg.DSN, Staging: cfg.Staging != "", BaseURL: cfg.BaseURL,
		NoView: cfg.NoView, NoTimers: cfg.NoTimers, LogDir: cfg.LogDir, LogMemory: cfg.LogMemory, LogDisk: cfg.LogDisk, Cluster: cfg.Cluster, Logger: cfg.Logger,
		SealKey: string(cfg.TokenKey)})
	if err != nil {
		return nil, err
	}
	reg := node.Reg
	moveStoredSettings(ctx, reg, cfg.TokenKey, cfg.Logger)
	moveDNSAdded(ctx, reg, cfg.Logger)
	if err := node.Start(ctx); err != nil {
		node.Close()
		return nil, err
	}
	srv, err := host.Serve(loaded, node, host.ServerOptions{BasePath: cfg.BasePath, SecureCookies: cfg.SecureCookies,
		FramedBy: cfg.FramedBy, ClientIP: cfg.ClientIP, Owners: cfg.Admins, Logger: cfg.Logger,
		TokenKey: cfg.TokenKey, SessionTTL: cfg.SessionTTL, Staging: cfg.Staging, MaxUploadBytes: cfg.MaxUploadBytes,
		BotDefence: cfg.BotDefence, ChallengeHeader: cfg.BotDefenceHeader, ChallengeValue: cfg.BotDefenceValue})
	if err != nil {
		node.Close()
		return nil, err
	}
	return &App{cfg: cfg, Model: loaded.Model, Reg: reg, Pages: loaded.Pages, log: cfg.Logger, node: node, srv: srv}, nil
}

// Close stops the delivery loops and releases the listeners and the log.
func (a *App) Close() error { return a.node.Close() }

// ServeHTTP serves the app, answering 404 for paths it does not own.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) { a.srv.ServeHTTP(w, r) }

// Handle serves r if the path belongs to the app and reports whether it did.
// Unclaimed paths are left for the next handler (e.g. Caddy's file server).
func (a *App) Handle(w http.ResponseWriter, r *http.Request) bool { return a.srv.Handle(w, r) }
