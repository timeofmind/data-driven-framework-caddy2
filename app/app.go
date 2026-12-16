// Package app serves one data-driven application: its pages (drawn by the
// framework's web-ux package from the app's page files), a JSON API with
// OpenAPI, sign-up and sessions, the model's access rules, file uploads
// mapped by the model's import blocks, and a calendar feed.
//
// It is a plain http.Handler-style component; the Caddy module in the parent
// package wraps it, and tests drive it with httptest.
package app

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/timeofmind/data-driven-framework-go/changelog"
	"github.com/timeofmind/data-driven-framework-go/expr"
	"github.com/timeofmind/data-driven-framework-go/generator"
	"github.com/timeofmind/data-driven-framework-go/listener"
	_ "github.com/timeofmind/data-driven-framework-go/listener/sql"
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/shop"
	"github.com/timeofmind/data-driven-framework-go/ux"
	webux "github.com/timeofmind/data-driven-framework-go/web-ux"
	_ "github.com/timeofmind/data-driven-framework-listeners/appbuilder"
	"github.com/timeofmind/data-driven-framework-listeners/cloudflare"
	_ "github.com/timeofmind/data-driven-framework-listeners/diskredundancy"
	_ "github.com/timeofmind/data-driven-framework-listeners/elasticsearch"
	_ "github.com/timeofmind/data-driven-framework-listeners/httpget"
	_ "github.com/timeofmind/data-driven-framework-listeners/image"
	_ "github.com/timeofmind/data-driven-framework-listeners/imagefetch"
	_ "github.com/timeofmind/data-driven-framework-listeners/imap"
	_ "github.com/timeofmind/data-driven-framework-listeners/llm"
	_ "github.com/timeofmind/data-driven-framework-listeners/mail"
	_ "github.com/timeofmind/data-driven-framework-listeners/mailservice"
	_ "github.com/timeofmind/data-driven-framework-listeners/media"
	_ "github.com/timeofmind/data-driven-framework-listeners/meilisearch"
	_ "github.com/timeofmind/data-driven-framework-listeners/openapi"
	_ "github.com/timeofmind/data-driven-framework-listeners/payment"
	_ "github.com/timeofmind/data-driven-framework-listeners/reserved"
	_ "github.com/timeofmind/data-driven-framework-listeners/shipping"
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

	UploadDir      string // where original uploads are kept ("" = not kept)
	MaxUploadBytes int64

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
	// listener.Staging says, no DNS kept, a banner on every page. The live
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
	// UMLPath serves the app's UML diagrams there ("" = not served);
	// UMLAdmins limits them to admins.
	UMLPath   string
	UMLAdmins bool
	// Cluster, when set, joins this node to the others (needs LogDir).
	Cluster *ClusterConfig

	// MediaURL and MediaToken reach the hosting's media library (dd-media)
	// for the admin Media page: the node's DD_MEDIA_URL and DD_MEDIA_TOKEN
	// when not set here; no token, no library (the page says so).
	MediaURL   string
	MediaToken string
	// MediaPublic is where the library's files are served from (the node's
	// DD_MEDIA_PUBLIC, e.g. the bucket's public address): the pages may load
	// pictures from there — a picture the image listener drew, a file an admin
	// put in the library — as from the app's own origin.
	MediaPublic string
	// GoogleClientID and GoogleClientSecret are the hosting's Google OAuth
	// client (the node's DD_GOOGLE_CLIENT_ID and DD_GOOGLE_CLIENT_SECRET):
	// what an owner connects their Google account with on Stats → Google.
	// Without them the page asks the owner for a client of their own.
	GoogleClientID, GoogleClientSecret string
	// GoogleRedirect and GoogleRelayKey, when both are set, are a relay for the
	// hosting's client (the node's DD_GOOGLE_REDIRECT and DD_GOOGLE_RELAY_KEY):
	// Google sends every app's owner back to the one address registered on the
	// client, which reads the app's own callback from the state, checks it was
	// signed with the key, and sends the browser on (docs/google-site-services.md).
	GoogleRedirect, GoogleRelayKey string

	// ClientIP returns the client address for rate limiting; defaults to RemoteAddr.
	ClientIP func(*http.Request) string
	Logger   *slog.Logger
}

// App serves one application.
type App struct {
	// memberPictures counts the pictures members add to formatted text (media.go).
	memberPictures pictureQuota
	cfg            Config
	man            *Manifest
	mediaLibrary   *expr.Expr      // the manifest's media_library rule, parsed
	uploads        *runtime.Handle // the upload view's class, if any
	Model          *model.Model
	Reg            *runtime.Registry
	Pages          *ux.Site
	engine         *ux.Engine
	site           *webux.Site
	auth           *runtime.Handle
	bySlug         map[string]*runtime.Handle // API resources
	limiter        *limiter
	log            *slog.Logger
	admins         map[string]bool // the owners: the configuration's admin logins
	// The admin area: its sections with the level each asks for, where the
	// Admins page is, and the admins kept in the app's data as last read.
	sections   []ux.Anchor
	adminsPath string
	specPath   string // the Specification page (spec.go)
	// protectPath is where the Bot Protection page is ("": no bot defence).
	protectPath string
	// dnsPath is where the DNS page is ("": no zone kept by the server), and
	// dns what this node knows of the zones.
	dnsPath string
	// checkoutPath is where Payment Checkout is ("": the app takes no payments).
	checkoutPath string
	dns          *dnsState
	adminMu      sync.Mutex
	// Sign-in providers (signin.go): where the page is, the providers as
	// they are set up, their discovery documents; signinHTTP is a test's
	// client in place of the guarded one.
	signinPath    string
	signinMu      sync.Mutex
	signinCache   []signinProvider
	signinCacheAt int64
	signinMeta    map[string]*oidcMeta
	signinHTTP    *http.Client
	adminCache    map[int64]int
	adminCacheAt  int64
	loc           *time.Location
	signer        *ux.Signer
	cancel        context.CancelFunc
	bg            context.Context // the app's lifetime, for what runs in the background
	// liveMemo: what checking a change for the event streams cost, kept a
	// moment, shared by every stream (live.go).
	liveMemo liveMemo
	// settingsMu: one pass at a time of opening destinations again with the
	// stored settings (syncSettings).
	settingsMu sync.Mutex
	// checkout: the Payment Checkout page's own settings (pay.go), as last read.
	// lookPath is where Look & Feel is ("": the app draws its own frame, which the
	// style settings do not reach).
	lookPath string
	// dataPath is where the Data Manager is.
	dataPath string
	// statsPath is where Stats → Server is; logsPath where Logs is ("": the
	// routing names no log store). liveConns: the pages that stay current
	// through this node now (stats.go).
	statsPath, logsPath string
	liveConns           atomic.Int64
	// googlePath is where Stats → Google is ("": the routing names no google
	// listener), googleName that listener, google what this node holds of
	// Google's answers; privacyAt is the app's privacy page ("": none), which
	// the consent bar links (google.go).
	googlePath, googleName, privacyAt string
	// waitingPath is where Stats → Waiting saves is (stats.go).
	waitingPath string
	google      *googleState
	lookMu      sync.Mutex
	look        *lookState
	// agentPath is where Sales Agent is ("": the app has no support window).
	agentPath    string
	agentMu      sync.Mutex
	agentVals    map[string]string
	checkoutMu   sync.Mutex
	checkoutVals map[string]string
	// the services owners activated on Service Configuration (unused.go)
	choicesMu sync.Mutex
	activated map[string]string
	// payHooks: what each payment listener's processor said of its webhook
	// to the app (pay.go), as last asked.
	payHooks payHookState
}

// New loads the model and pages, connects, brings the database up to date
// (never dropping anything) and prepares the pages' templates.
func New(ctx context.Context, cfg Config) (*App, error) {
	if cfg.AppDir == "" {
		return nil, errors.New("datadriven: app directory is required")
	}
	man, err := LoadManifest(cfg.AppDir)
	if err != nil {
		return nil, err
	}
	if man.Name == "" {
		man.Name = "Data-driven app"
	}
	if man.Timezone == "" {
		man.Timezone = "UTC"
	}
	loc, err := time.LoadLocation(man.Timezone)
	if err != nil {
		return nil, fmt.Errorf("app.yaml timezone: %w", err)
	}
	files, err := man.ModelFiles()
	if err != nil {
		return nil, err
	}
	pageFiles, err := man.PageFiles()
	if err != nil {
		return nil, err
	}
	cfg.BasePath = strings.TrimRight(cfg.BasePath, "/")
	// Every app has its diagrams: where the server names no place for them, they
	// are in the admin area, for admins alone (linked from Specification).
	if cfg.UMLPath == "" {
		cfg.UMLPath, cfg.UMLAdmins = "/admin/diagrams", true
	}
	cfg.UMLPath = "/" + strings.Trim(cfg.UMLPath, "/")
	if cfg.SessionTTL == 0 {
		cfg.SessionTTL = 30 * 24 * time.Hour
	}
	if cfg.MaxUploadBytes == 0 {
		cfg.MaxUploadBytes = 25 << 20
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	// The commerce classes and pages (shop) join an app that sells something.
	// the components the app uses come first: a class of the app's own by the same
	// name replaces a component's
	usedModel, err := man.Uses.Model()
	if err != nil {
		return nil, fmt.Errorf("app.yaml: %w", err)
	}
	m, err := shop.Load(append(usedModel, frameworkSources(files)...)...)
	if err != nil {
		return nil, err
	}
	pages, err := shop.LoadSiteWith(m, man.Uses.Pages, pageFiles...)
	if err != nil {
		return nil, err
	}
	if err := noFrameworkViews(pages); err != nil {
		return nil, err
	}
	// A staging copy's listeners are opened as listener.Staging says (one app
	// per process).
	listener.SetStaging(cfg.Staging != "")
	reg, err := openRegistry(m, man, cfg)
	if err != nil {
		return nil, fmt.Errorf("datadriven: database: %w", err)
	}
	reg.SetLocation(loc) // "today" in the model's rules, and every stamp
	// What a destination's messages are made from is the framework's: the
	// app's directory (its templates) and its public address (.base_url).
	reg.Dir, reg.BaseURL = cfg.AppDir, cfg.BaseURL
	// A node starts whether or not its database can be reached: the tables
	// of a store that does not answer are checked when it does (awaitStores),
	// and until then it is away, as it is when it stops answering later —
	// saves are in memory and on this node's disk, and reads that need it say so.
	var waiting []string
	for name, l := range reg.Listeners {
		if !l.Caps().Schema {
			continue
		}
		if err := prepareStore(ctx, reg, m, name, l, cfg.Logger); err != nil {
			if !unreachable(err) {
				reg.Close()
				return nil, fmt.Errorf("datadriven: schema (%s): %w", name, err)
			}
			cfg.Logger.Warn("a store cannot be reached as this node starts; it starts without it, and the store's tables are checked when it answers", "listener", name, "error", err)
			reg.AwaitStore(name)
			waiting = append(waiting, name)
		}
	}
	for _, slot := range reg.Unheld() {
		cfg.Logger.Info("a slot no store is subscribed to: it is kept in memory only, and is empty once its record is read again from its source", "slot", slot)
	}
	if len(waiting) == 0 {
		if added, err := reg.EnsureVersions(ctx); err != nil {
			reg.Close()
			return nil, fmt.Errorf("datadriven: versions: %w", err)
		} else if len(added) > 0 {
			cfg.Logger.Info("added record versions", "tables", added)
		}
	}
	// The settings admins stored on the Service Configuration page: the
	// destinations that have some are opened again with them.
	reopenStored(ctx, reg, cfg.TokenKey, cfg.Logger)
	if !cfg.NoView {
		reg.EnableView()
	}
	bg, cancel := context.WithCancel(context.Background())
	if len(waiting) > 0 {
		go awaitStores(bg, reg, m, waiting, cfg.Logger)
	}
	if cfg.LogDir != "" {
		disk := cfg.LogDisk
		if disk <= 0 {
			disk = 1 << 30
		}
		lg, err := changelog.Open(cfg.LogDir, changelog.Options{ModelHash: m.Hash(), NoSync: true, HeldBytes: cfg.LogMemory, AlertBytes: disk / 4, HardBytes: disk,
			Alert: func(size int64) { cfg.Logger.Error("the change log is large: a destination is behind", "bytes", size) }})
		if err != nil {
			cancel()
			reg.Close()
			return nil, fmt.Errorf("datadriven: change log: %w", err)
		}
		reg.UseLog(bg, lg, runtime.LogOptions{Logger: cfg.Logger})
	}
	if cfg.Cluster != nil {
		if cfg.LogDir == "" {
			cancel()
			reg.Close()
			return nil, errors.New("datadriven: a cluster needs change_log")
		}
		if err := joinCluster(bg, reg, cfg); err != nil {
			cancel()
			reg.Close()
			return nil, err
		}
	}
	// The model's timed triggers (a clock running out): fired by the
	// cluster's leader, or by the only node, after the log has been replayed.
	if !cfg.NoTimers {
		reg.StartTimers(bg, cfg.Logger)
	}
	// What the framework derives and keeps (docs/searches-at-scale.md):
	// kept values new to the data, and the view indexes of the pages' lists
	// not built yet — in the background; lists read through the join
	// classes until their index is ready.
	settle := func() error {
		start := time.Now()
		if err := reg.SettleDerived(bg); err != nil {
			return err
		}
		if n := len(m.ViewIndexes()); n > 0 {
			cfg.Logger.Info("view indexes ready", "count", n, "took_ms", time.Since(start).Milliseconds())
		}
		return nil
	}
	if reg.HasDerived() {
		if reg.Dialect != nil && reg.Dialect.Name() == "sqlite" {
			// one writer at a time: before anything else writes
			if err := settle(); err != nil {
				cfg.Logger.Error("view indexes and kept values: not settled; lists read through their join classes", "error", err)
			}
		} else {
			// In a rolling upgrade the first node restarted can't settle while the
			// others still run a version without the new view index (they refuse
			// its rows): it tries again until they have caught up.
			go settleUntilDone(bg, settle, cfg.Logger, settleRetryFirst, settleRetryMax)
		}
	}
	key := cfg.TokenKey
	if len(key) == 0 {
		key = []byte(randomToken())
	}
	a := &App{cfg: cfg, man: man, Model: m, Reg: reg, Pages: pages, bySlug: map[string]*runtime.Handle{},
		limiter: newLimiter(), log: cfg.Logger, admins: map[string]bool{}, loc: loc, cancel: cancel, bg: bg}
	for _, ad := range cfg.Admins {
		if ad = strings.ToLower(strings.TrimSpace(ad)); ad != "" {
			a.admins[ad] = true
		}
	}
	a.signer = ux.NewSigner(key)
	// Every routed class's template must load now, not at the first delivery.
	if reg.Routing != nil {
		if err := reg.CheckTemplates(ctx); err != nil {
			cancel()
			reg.Close()
			return nil, err
		}
		// What the routing has the framework ask the services (a route's
		// every, the routing's asks): on the leader alone.
		reg.StartAsks(bg)
		// A listener whose routing says start: records is sent what was
		// made before it was there (a search index added to an app with
		// data): once, by the leader, noted in the database.
		reg.StartFeeds(bg)
	}
	if p, _ := pages.Match(servicesPath); p != nil {
		cancel()
		reg.Close()
		return nil, fmt.Errorf("%s: the path %s is the server's own (Service Configuration)", p.File, servicesPath)
	}
	if p, _ := pages.Match(mediaPath); p != nil {
		cancel()
		reg.Close()
		return nil, fmt.Errorf("%s: the path %s is the server's own (Media)", p.File, mediaPath)
	}
	adminsAt := adminsPath
	if p, _ := pages.Match(adminsPath); p != nil {
		// An app made before the server had an Admins page may have one of
		// its own there: it keeps it, and the server's goes beside it.
		adminsAt = adminsPathTaken
		cfg.Logger.Warn("the app has a page of its own where the server's Admins page goes; the server's is at "+adminsPathTaken, "page", p.File)
	}
	specAt := specPath
	if p, _ := pages.Match(specPath); p != nil {
		specAt = specPathTaken // the app's own page there stays the app's
	}
	// The Sign-in page is there when the routing names a signin listener,
	// as a service is on the Service Configuration page when the routing
	// names its listener.
	signinAt := ""
	if _, err := reg.AuthClass(); err == nil && signinRouted(reg) {
		signinAt = signinPath
		if p, _ := pages.Match(signinPath); p != nil {
			signinAt = signinPathTaken // the app's own page there stays the app's
		}
	}
	protectAt := ""
	if cfg.BotDefence != "" {
		protectAt = protectPath
		if p, _ := pages.Match(protectPath); p != nil {
			protectAt = protectPathTaken // the app's own page there stays the app's
		}
	}
	// The DNS page is there when the routing names a cloudflare listener no
	// class is routed to (a live app's zone), and is where the zone is set up.
	dnsAt := ""
	if len(dnsListenerNames(reg)) > 0 {
		dnsAt = dnsPath
		if p, _ := pages.Match(dnsPath); p != nil {
			dnsAt = dnsPathTaken // the app's own page there stays the app's
		}
		a.dns = &dnsState{errs: map[string]error{}, kick: make(chan struct{}, 1)}
	}
	// Payment Checkout is there when the routing names a payment listener.
	checkoutAt := ""
	for _, l := range reg.Routing.Listeners {
		if isPaymentType(l.Type) {
			checkoutAt = checkoutPath
			if p, _ := pages.Match(checkoutPath); p != nil {
				checkoutAt = checkoutPathTaken // the app's own page there stays the app's
			}
		}
	}
	// Sales Agent is there when a page carries the support window and the routing
	// names a language model to answer it.
	// Look & Feel is there when the frame is the framework's (a declared shell: the
	// style settings are its <html>'s).
	lookAt := ""
	if man.Layout != nil {
		lookAt = lookPath
		if p, _ := pages.Match(lookPath); p != nil {
			lookAt = lookPathTaken // the app's own page there stays the app's
		}
	}
	agentAt := ""
	if len(agentPages(pages)) > 0 {
		for _, l := range reg.Routing.Listeners {
			if l.Type == "llm" {
				agentAt = agentPath
				if p, _ := pages.Match(agentPath); p != nil {
					agentAt = agentPathTaken // the app's own page there stays the app's
				}
			}
		}
	}
	// The Data Manager is in every app's admin area, under Advanced.
	dataAt := dataPath
	if p, _ := pages.Match(dataPath); p != nil {
		dataAt = dataPathTaken // the app's own page there stays the app's
	}
	// Stats → Server is in every app's admin area; Logs, under Advanced, when
	// the routing names a log store (stats.go).
	statsAt := statsServerPath
	if p, _ := pages.Match(statsServerPath); p != nil {
		statsAt = statsServerTaken // the app's own page there stays the app's
	}
	// Stats → Waiting saves is in every app's admin area (stats.go).
	waitingAt := waitingPath
	if p, _ := pages.Match(waitingPath); p != nil {
		waitingAt = waitingPathTaken // the app's own page there stays the app's
	}
	logsAt := ""
	if logsListenerName(reg) != "" {
		logsAt = logsPath
		if p, _ := pages.Match(logsPath); p != nil {
			logsAt = logsPathTaken // the app's own page there stays the app's
		}
	}
	// Stats → Google is there when the routing has a google listener: every
	// live app's does (googleRoute).
	googleAt := ""
	a.google = &googleState{figures: map[string]googleKept{}}
	if a.googleName = googleListenerName(reg); a.googleName != "" {
		googleAt = googlePath
		if p, _ := pages.Match(googlePath); p != nil {
			googleAt = googlePathTaken // the app's own page there stays the app's
		}
	}
	for _, at := range []string{"/privacy", "/privacy-policy"} {
		if p, _ := pages.Match(at); p != nil && a.privacyAt == "" {
			a.privacyAt = at
		}
	}
	adminSections, err := loadAdminSections(cfg.AppDir, pages, adminsAt, specAt, signinAt, protectAt, dnsAt, checkoutAt, agentAt, lookAt, dataAt, statsAt, waitingAt, logsAt, googleAt)
	if err != nil {
		cancel()
		reg.Close()
		return nil, err
	}
	a.sections, a.adminsPath, a.signinPath, a.protectPath, a.dnsPath = adminSections, adminsAt, signinAt, protectAt, dnsAt
	a.specPath = specAt
	a.checkoutPath = checkoutAt
	a.agentPath = agentAt
	a.lookPath = lookAt
	a.dataPath = dataAt
	a.statsPath, a.logsPath = statsAt, logsAt
	a.googlePath = googleAt
	a.waitingPath = waitingAt
	for _, n := range reg.ClassNames() {
		if frameworkClass(n) {
			continue
		}
		h := reg.MustClass(n)
		a.bySlug[generator.ResourcePath(h.Class)] = h
	}
	if h, err := reg.AuthClass(); err == nil {
		a.auth = h
	}
	fail := func(err error) (*App, error) {
		cancel()
		reg.Close()
		return nil, err
	}
	if err := a.resetClassOK(); err != nil {
		return fail(err)
	}
	if c := pages.UploadClass(); c != nil {
		if len(acceptedFormats(c)) == 0 {
			return fail(fmt.Errorf("upload: none of %v has a file reader (available: %v)", c.Import.Formats, importerNames()))
		}
		a.uploads = reg.MustClass(c.Name)
	}
	if a.engine, err = ux.NewEngine(pages, reg, cfg.Logger, loc); err != nil {
		return fail(err)
	}
	a.engine.Signer = a.signer
	if man.Currency != "" {
		if len(man.Currency) != 3 || strings.ToUpper(man.Currency) != man.Currency || strings.Trim(man.Currency, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "" {
			return fail(fmt.Errorf("app.yaml: currency %q is not a currency's code (CAD, USD, EUR)", man.Currency))
		}
		a.engine.Currency = man.Currency
	}
	if man.MediaLibrary != "" {
		if a.mediaLibrary, err = expr.Parse(man.MediaLibrary); err != nil {
			return fail(fmt.Errorf("app.yaml: media_library: %w", err))
		}
	}
	a.engine.Pay, a.engine.PayPath, a.engine.Shop = a.payOffer, payPath, a.shopValues
	// how the edge marks a write it challenged: the hosting's hashcash's way,
	// unless the configuration says another
	challengeHeader, challengeValue := cfg.BotDefenceHeader, cfg.BotDefenceValue
	if cfg.BotDefence != "" && challengeHeader == "" {
		challengeHeader, challengeValue = "X-SiteProtect", "challenge"
	}
	a.site, err = webux.New(webux.Options{
		Engine: a.engine, Name: man.Name, Tagline: man.Tagline, Nav: man.Nav, ThemeDir: man.ThemeDir(), MobileDir: man.MobileDir(), Layout: man.Layout,
		Signup: a.auth != nil && man.signupEnabled(), Reset: a.resetEnabled(), Log: cfg.Logger,
		Upload: a.uploadView, UploadInfo: a.uploadInfo, AdminSections: adminNav(adminSections, specAt, dataAt, statsAt, waitingAt, logsAt, googleAt), AdminNotices: a.adminNotices, AdminSectionShown: a.adminSectionShown,
		SupportOn:    a.agentOn,
		Look:         a.lookOverlay,
		Analytics:    a.analyticsFor,
		Meta:         a.headMeta,
		SolverScript: cfg.BotDefence, ChallengeHeader: challengeHeader, ChallengeValue: challengeValue,
		Templates: serverTemplates(),
		Routes:    webux.Routes{Spec: specAt},
		Watch: func(n int) (<-chan runtime.Notice, func()) {
			if a.Reg.View == nil {
				return nil, func() {}
			}
			return a.Reg.View.Watch(n)
		},
		Version: func() int64 {
			if a.Reg.View == nil {
				return 0
			}
			return a.Reg.View.AppliedVersion()
		},
		Staging:       stagingBanner(cfg.Staging),
		FramedBy:      cfg.FramedBy,
		StagingLink:   stagingLink(cfg.Staging),
		MemberImages:  func(rq *webux.Request) bool { return a.memberImages(rq.Viewer) },
		MemberLibrary: func(rq *webux.Request) bool { return a.memberLibrary(rq.R.Context(), rq.Viewer) },
		SignedOut: func(rq *webux.Request) {
			if rq.Viewer != nil {
				a.endAllSessions(rq.R.Context(), rq.Viewer.ID)
				a.dropIdentities(rq.R.Context(), rq.Viewer.ID)
			}
			a.clearSession(rq.W)
		},
	})
	if err != nil {
		return fail(err)
	}
	// What owners chose on the settings pages, as stored: read before the
	// first request.
	{
		values, _ := storedSettings(ctx, a.Reg, a.cfg.TokenKey, slog.New(slog.DiscardHandler))
		a.setCheckoutValues(values[checkoutSettings])
		a.setAgentValues(values[agentSettings])
		a.setLookValues(values[lookSettings])
		a.setActivated(values[activatedSettings])
	}
	a.Reg.Compose = a.composeAgent
	go a.watchSettings()
	a.Reg.Connections = func() int { return int(a.liveConns.Load()) }
	go a.keepHours(a.bg) // each node keeps a summary of its own hours (stats.go)
	go a.startGoogle(a.bg, 2*time.Minute)
	if a.auth != nil {
		go a.forgetOldLinks(a.bg) // a link's address held past its time by a node that stopped
	}
	if cfg.Staging == "" {
		a.startPayHooks(a.bg) // a staging copy charges nothing: no processor is told of it
	}
	if a.dns != nil && cfg.Staging == "" {
		a.startDNS(a.bg) // a staging copy never touches the live app's DNS
	}
	return a, nil
}

// stagingBanner is a staging copy's banner ("" for a live node).
func stagingBanner(staging string) string {
	if staging == "" {
		return ""
	}
	if staging == "on" {
		return "Preview — a copy of the live site's data. Nothing done here reaches the live site: no mail is sent and no payment is charged."
	}
	return "Preview — a copy of the live site's data. Nothing done here reaches the live site (no mail is sent, no payment is charged):"
}

// stagingLink is the live site's address for the banner, when staging names one.
func stagingLink(staging string) string {
	if staging == "" || staging == "on" {
		return ""
	}
	return staging
}

// reopen opens a destination again with the settings an admin saved
// (Registry.Reopen), and then does what the app does for one newly open: a
// zone given its settings is checked and its records put in place, a payment
// processor is asked for its webhook. What a destination is handed and where
// its reply is kept are the framework's (runtime/outlet.go): there is
// nothing of the app's to attach to one.
func (a *App) reopen(ctx context.Context, name string, settings map[string]string) error {
	if err := a.Reg.Reopen(ctx, name, settings, nil); err != nil {
		return err
	}
	switch typ := a.Reg.Routing.Listeners[name].Type; {
	case typ == cloudflare.Type:
		a.kickDNS()
	case isPaymentType(typ):
		a.kickPayHooks()
	}
	// A template of a class routed to it that is missing or broken is said
	// now; a change that needs it is parked with the same reason.
	if err := a.Reg.CheckTemplates(ctx); err != nil {
		a.log.Warn("a destination's template does not load; what needs it is parked", "listener", name, "error", err)
	}
	return nil
}

// openRegistry binds the model to the app's routing files, or, without any,
// to the one database the server configures.
func openRegistry(m *model.Model, man *Manifest, cfg Config) (*runtime.Registry, error) {
	files := man.RoutingFiles()
	if len(files) == 0 {
		return runtime.Open(m, cfg.Driver, cfg.DSN)
	}
	rt, err := routing.Load(files...)
	if err != nil {
		return nil, err
	}
	if err := shop.Route(rt, m); err != nil { // an app's ShopPayment goes to its payment listener
		return nil, err
	}
	if err := adminLinkRoute(rt, man.Name); err != nil { // an admin's sign-in link goes to its mail listener
		return nil, err
	}
	imageFetchRoute(rt)  // the Media page's pictures from an address are fetched by a listener
	googleRoute(rt, cfg) // a live app's Stats → Google asks a listener, there to be set up from the page
	// A destination the routing names without all its settings (a bucket
	// without its keys) is not a failed start: it waits, parking what flows
	// to it, for an admin to configure it on the Service Configuration page
	// — or for the settings stored there already (reopenStored).
	return runtime.OpenRoutedWith(m, rt, runtime.OpenOptions{Unconfigured: true, Logger: cfg.Logger, Dir: cfg.AppDir})
}

// prepareStore has a store make its tables and columns what the model and
// the routing say it holds.
func prepareStore(ctx context.Context, reg *runtime.Registry, m *model.Model, name string, l listener.Listener, log *slog.Logger) error {
	res, err := l.Prepare(ctx, m, reg.PrepareOptions(name)) // the classes it holds, and of each the slots its route subscribes it to
	if err != nil {
		return err
	}
	for _, t := range res.Created {
		log.Info("created table", "listener", name, "table", t)
	}
	for _, c := range res.Added {
		log.Info("added column", "listener", name, "column", c)
	}
	for _, p := range res.Pending {
		log.Warn("schema difference needs a manual migration", "listener", name, "detail", p)
	}
	return nil
}

// unreachable reports whether an error is of a store that does not answer
// (not there, not listening, too slow), as against one that answers and
// refuses: the first is waited for, the second is a mistake to be told of.
func unreachable(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	msg := strings.ToLower(err.Error())
	for _, part := range []string{"connection refused", "no such host", "i/o timeout", "invalid connection", "connection reset", "broken pipe", "no route to host", "network is unreachable", "unexpected eof", "bad connection", "no such file or directory"} {
		if strings.Contains(msg, part) {
			return true
		}
	}
	return false
}

// awaitStores checks, when each answers, the tables of the stores that
// could not be reached as the node started, and then has them handed what
// has waited for them.
func awaitStores(ctx context.Context, reg *runtime.Registry, m *model.Model, names []string, log *slog.Logger) {
	left := append([]string(nil), names...)
	for len(left) > 0 {
		select {
		case <-ctx.Done():
			return
		case <-time.After(2 * time.Second):
		}
		var still []string
		for _, name := range left {
			if err := prepareStore(ctx, reg, m, name, reg.Listeners[name], log); err != nil {
				still = append(still, name)
				continue
			}
			log.Info("a store that could not be reached as this node started answers; its tables are checked", "listener", name)
		}
		if len(still) == 0 {
			// every store is there: the versions the source keeps, then they are handed what waits
			if added, err := reg.EnsureVersions(ctx); err != nil {
				still = names
			} else {
				if len(added) > 0 {
					log.Info("added record versions", "tables", added)
				}
				for _, name := range names {
					reg.StoreReady(name)
				}
			}
		}
		left = still
	}
}

// Close stops the delivery loops and releases the listeners and the log.
func (a *App) Close() error {
	a.cancel()
	err := a.Reg.Close()
	if a.Reg.Log != nil {
		if lerr := a.Reg.Log.Close(); lerr != nil && err == nil {
			err = lerr
		}
	}
	return err
}

// ServeHTTP serves the app, answering 404 for paths it does not own.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !a.Handle(w, r) {
		http.NotFound(w, r)
	}
}

// Handle serves r if the path belongs to the app and reports whether it did.
// Unclaimed paths are left for the next handler (e.g. Caddy's file server).
func (a *App) Handle(w http.ResponseWriter, r *http.Request) bool {
	path := r.URL.Path
	if a.cfg.BasePath != "" {
		if path != a.cfg.BasePath && !strings.HasPrefix(path, a.cfg.BasePath+"/") {
			return false
		}
		path = strings.TrimPrefix(path, a.cfg.BasePath)
	}
	if path == "" {
		path = "/"
	}
	if path == healthPath {
		a.health(w, r)
		return true
	}
	if path == lookSheetPath {
		a.lookSheet(w, r)
		return true
	}
	parts := strings.Split(strings.Trim(path, "/"), "/")
	// Read your writes across the nodes: the browser carries the newest
	// version it was answered with (the seen cookie), and a node that has not
	// applied it yet waits before answering — so a page or an API read that a
	// load balancer sends to the other node is never older than the last
	// write this browser made. The cookie is set as each answer goes out,
	// with what this node had applied by then.
	if a.Reg.View != nil && parts[0] != "static" && parts[0] != "_dd" {
		if c, err := r.Cookie(seenCookie); err == nil {
			if seen, _ := strconv.ParseInt(c.Value, 10, 64); seen > 0 {
				a.Reg.View.WaitApplied(r.Context(), seen, 1500*time.Millisecond)
			}
		}
		w = &seenWriter{ResponseWriter: w, app: a}
	}
	rq := &request{app: a, w: w, r: r}
	h := w.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "same-origin")
	if len(a.cfg.FramedBy) == 0 {
		h.Set("X-Frame-Options", "DENY")
	}
	h.Set("Content-Security-Policy", a.csp())

	feedPage, _ := a.Pages.FeedCalendar()
	switch {
	case parts[0] == "static" && len(parts) >= 2:
		a.site.ServeStatic(a.webRequest(rq), strings.Join(parts[1:], "/"))
	case path == "/_dd/admin" && a.auth != nil:
		a.wrap(rq, a.adminLink)
	case path == loginLinkPath && a.auth != nil:
		a.wrap(rq, a.adminLogin)
	case strings.HasPrefix(path, signinRoute) && a.auth != nil:
		a.wrap(rq, func(rq *request) error { return a.signin(rq, strings.TrimPrefix(path, signinRoute)) })
	case path == mediaAPIPath || strings.HasPrefix(path, mediaAPIPath+"/"):
		a.mediaAPI(rq, strings.Split(strings.Trim(strings.TrimPrefix(path, mediaAPIPath), "/"), "/"))
	case path == statsNowPath:
		a.wrap(rq, a.statsNow)
	case path == waitingAskPath:
		a.wrap(rq, a.waitingAsk)
	case path == logsAskPath && a.logsPath != "":
		a.wrap(rq, a.logsAsk)
	case path == googleConnectPath && a.googlePath != "":
		a.wrap(rq, a.googleConnect)
	case path == googleCallbackPath && a.googlePath != "":
		a.wrap(rq, a.googleReturn)
	case path == googleFiguresPath && a.googlePath != "":
		a.wrap(rq, a.googleFigures)
	case parts[0] == "_dd" && len(parts) == 2:
		if !a.site.ServeScript(a.webRequest(rq), parts[1]) {
			http.NotFound(w, r)
		}
	case strings.HasPrefix(path, payHookPath):
		a.payHook(w, r, strings.TrimPrefix(path, payHookPath))
	case strings.HasPrefix(path, payPath+"/"):
		a.wrap(rq, func(rq *request) error { return a.pay(rq, strings.TrimPrefix(path, payPath)) })
	case path == servicesPath:
		a.wrap(rq, a.services)
	case a.checkoutPath != "" && path == a.checkoutPath:
		a.wrap(rq, a.checkout)
	case a.agentPath != "" && path == a.agentPath:
		a.wrap(rq, a.agent)
	case a.lookPath != "" && path == a.lookPath:
		a.wrap(rq, a.lookAdmin)
	case path == a.dataPath:
		a.wrap(rq, a.dataAdmin)
	case path == a.statsPath:
		a.wrap(rq, a.statsAdmin)
	case path == statsPath && a.statsPath != "":
		http.Redirect(w, r, a.url(a.statsPath), http.StatusSeeOther) // the menu's own address: its first page
	case path == a.waitingPath:
		a.wrap(rq, a.waitingAdmin)
	case a.logsPath != "" && path == a.logsPath:
		a.wrap(rq, a.logsAdmin)
	case a.googlePath != "" && path == a.googlePath:
		a.wrap(rq, a.googleAdmin)
	case path == mediaPath:
		a.wrap(rq, a.mediaAdmin)
	case a.protectPath != "" && path == a.protectPath:
		a.wrap(rq, a.protectionAdmin)
	case a.dnsPath != "" && path == a.dnsPath:
		a.wrap(rq, a.dnsAdmin)
	case path == a.adminsPath:
		a.wrap(rq, a.adminsAdmin)
	case path == a.specPath:
		a.wrap(rq, a.specAdmin)
	case path == a.signinPath && a.auth != nil:
		a.wrap(rq, a.signinAdmin)
	case path == "/signup" && a.auth != nil && (a.man.signupEnabled() || a.adminSignup(rq) != ""):
		a.wrap(rq, a.signup)
	case path == "/login" && a.auth != nil:
		a.wrap(rq, a.login)
	case path == "/forgot" && a.resetEnabled():
		a.wrap(rq, a.forgot)
	case path == "/reset" && a.resetEnabled():
		a.wrap(rq, a.reset)
	case path == "/logout" && a.auth != nil:
		a.wrap(rq, a.logout)
	case path == "/me" && a.auth != nil:
		a.wrap(rq, a.me)
	case feedPage != nil && a.auth != nil && path == strings.TrimRight(feedPage.Path, "/")+"/feed":
		a.wrap(rq, a.feedPage)
	case feedPage != nil && a.auth != nil && strings.HasPrefix(path, strings.TrimRight(feedPage.Path, "/")+"/feed/"):
		a.feedICS(w, r, strings.TrimPrefix(path, strings.TrimRight(feedPage.Path, "/")+"/feed/"))
	case parts[0] == "api" && len(parts) >= 2 && parts[1] == "v1":
		a.api(rq, parts[2:])
	case a.cfg.UMLPath != "" && (path == a.cfg.UMLPath || strings.HasPrefix(path, a.cfg.UMLPath+"/")):
		a.wrap(rq, func(rq *request) error {
			a.serveUML(rq, strings.TrimPrefix(path, a.cfg.UMLPath))
			return nil
		})
	default:
		if p, _ := a.Pages.Match(path); p == nil {
			return false
		}
		// A page in a section of the admin area that names a level is for
		// the admins whose authority reaches it.
		level := a.sectionLevel(path)
		if r.Method == http.MethodGet && r.URL.Query().Get("_live") == "1" {
			a.wrap(rq, func(rq *request) error {
				if level > 0 && !rq.p.AdminAllowed(level) {
					return errForbidden
				}
				return a.live(rq, path)
			})
			return true
		}
		a.wrap(rq, func(rq *request) error {
			if level > 0 && !rq.p.AdminAllowed(level) {
				if rq.p == nil {
					return errStatus(http.StatusUnauthorized, "Please sign in first")
				}
				return errForbidden
			}
			// A redraw after a push names the newest version the browser was
			// pushed (by any node): this node waits to have applied it, so
			// the page is never older than the push that asked for it.
			if seen, _ := strconv.ParseInt(r.URL.Query().Get("_seen"), 10, 64); seen > 0 {
				a.Reg.View.WaitApplied(rq.ctx(), seen, 1500*time.Millisecond)
			}
			a.site.ServePage(a.webRequest(rq), path)
			return nil
		})
	}
	return true
}

// seenCookie carries the newest applied version a browser was answered with.
const seenCookie = "dd_seen"

// seenWriter sets the seen cookie as the answer's headers go out, to the
// version this node has applied by then — after the request's own writes.
type seenWriter struct {
	http.ResponseWriter
	app  *App
	done bool
}

func (s *seenWriter) stamp() {
	if s.done {
		return
	}
	s.done = true
	if v := s.app.Reg.View.AppliedVersion(); v > 0 {
		http.SetCookie(s.ResponseWriter, s.app.cookie(&http.Cookie{Name: seenCookie, Value: strconv.FormatInt(v, 10), Path: s.app.cookiePath(),
			HttpOnly: true, Secure: s.app.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: 86400}))
	}
}

func (s *seenWriter) WriteHeader(code int) { s.stamp(); s.ResponseWriter.WriteHeader(code) }

func (s *seenWriter) Write(b []byte) (int, error) {
	s.stamp()
	return s.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the flusher beneath (the live
// event streams).
func (s *seenWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// request carries per-request state.
type request struct {
	app     *App
	w       http.ResponseWriter
	r       *http.Request
	p       *runtime.Principal
	csrf    string
	session string // the session's hash, for fetch tokens
}

// ctx is the request's context: what is written through it without a zone
// of its own (a time in a script's JSON) is in the viewer's zone, as the
// request says it (X-DD-Timezone, or the zone's cookie).
func (rq *request) ctx() context.Context {
	c := rq.r.Context()
	if _, zone := webux.ViewerClock(rq.r); zone != "" {
		if loc, err := time.LoadLocation(zone); err == nil {
			return runtime.WithZone(c, loc)
		}
	}
	return c
}

func (a *App) webRequest(rq *request) *webux.Request {
	wr := &webux.Request{W: rq.w, R: rq.r, Viewer: rq.p, CSRF: rq.csrf, Base: a.cfg.BasePath, Session: rq.session}
	if a.guestsOffered() {
		wr.Guest = func() (*runtime.Principal, error) { return a.newGuest(rq) }
	}
	return wr
}

// httpError is returned by handlers to produce an error page or JSON error.
type httpError struct {
	status int
	msg    string
	fields runtime.FieldErrors
}

func (e *httpError) Error() string { return e.msg }

func errStatus(status int, msg string) error { return &httpError{status: status, msg: msg} }

var (
	errNotFound  = errStatus(http.StatusNotFound, "Not found")
	errForbidden = errStatus(http.StatusForbidden, "You don't have permission to do that")
)

// wrap resolves the session and CSRF cookie, checks the CSRF token of a
// POST, runs the handler, and renders an error page if it fails.
func (a *App) wrap(rq *request, fn func(*request) error) {
	a.resolveSession(rq)
	a.ensureCSRF(rq)
	a.byBrowser(rq)
	if rq.r.Method == http.MethodPost && !a.fetchTokenOK(rq) && !a.checkCSRF(rq, rq.r.PostFormValue("_csrf")) {
		if rq.r.PostFormValue("_json") == "1" {
			writeJSON(rq, http.StatusForbidden, runtime.ErrorJSON(runtime.FailureForStatus(http.StatusForbidden, "Your page expired. Reload it and try again.", nil)))
			return
		}
		a.renderError(rq, errStatus(http.StatusForbidden, "Your form expired. Go back, reload the page and try again."))
		return
	}
	if rq.r.Method == http.MethodPost && rq.p != nil && rq.p.Guest && a.rateLimited(rq, "guest-write", a.man.guestWritesPerHour(), time.Hour) {
		a.renderError(rq, errStatus(http.StatusTooManyRequests, "Too many changes from your network. Please try again later."))
		return
	}
	if err := fn(rq); err != nil {
		a.renderError(rq, err)
	}
}

// fetchTokenOK reports whether a POST carries a fetch token of this session:
// it then proves the request came from a page the server issued (the
// engine checks the page and view too).
func (a *App) fetchTokenOK(rq *request) bool {
	tok := rq.r.PostFormValue(ux.ParamFetch)
	if tok == "" || rq.session == "" {
		return false
	}
	c, ok := a.signer.Verify(tok)
	return ok && c.Session == rq.session
}

func (a *App) renderError(rq *request, err error) {
	var he *httpError
	if errors.As(err, &he) {
		a.site.RenderError(a.webRequest(rq), he.status, he.msg)
		return
	}
	a.site.Error(a.webRequest(rq), err)
}

func (a *App) url(path string) string { return a.cfg.BasePath + path }

func (a *App) requireLogin(rq *request) error {
	if rq.p == nil {
		return errStatus(http.StatusUnauthorized, "Please sign in first")
	}
	return nil
}

// ---- sessions ----

const (
	sessionCookie = "dd_session"
	csrfCookie    = "dd_csrf"
)

func tokenHash(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

func randomToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// startSession begins a session for a principal. rotate renews the CSRF
// token too — at a sign-in or sign-up, where the privilege changes; not when a
// visitor becomes a guest, so a client's token stays good across that write.
func (a *App) startSession(rq *request, principalID int64, rotate bool) error {
	tok, err := a.newSession(rq.ctx(), principalID)
	if err != nil {
		return err
	}
	http.SetCookie(rq.w, a.cookie(&http.Cookie{Name: sessionCookie, Value: tok, Path: a.cookiePath(), HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: int(a.cfg.SessionTTL.Seconds())}))
	if rotate {
		rq.csrf = randomToken()
		a.setCSRFCookie(rq)
	}
	rq.session = tokenHash(tok)
	return nil
}

func (a *App) endSession(rq *request) {
	if c, err := rq.r.Cookie(sessionCookie); err == nil {
		a.dropSessions(rq.ctx(), runtime.Eq("token_hash", tokenHash(c.Value)))
	}
	a.clearSession(rq.w)
	rq.p = nil
	rq.session = ""
}

func (a *App) clearSession(w http.ResponseWriter) {
	http.SetCookie(w, a.cookie(&http.Cookie{Name: sessionCookie, Value: "", Path: a.cookiePath(), HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode, MaxAge: -1}))
}

func (a *App) endAllSessions(ctx context.Context, principalID int64) {
	a.dropSessions(ctx, runtime.Eq("principal_id", principalID))
}

func (a *App) resolveSession(rq *request) {
	if a.auth == nil || rq.p != nil {
		return
	}
	// A browser may hold the cookie twice — one from before the app was shown
	// in a frame (unpartitioned), one since (Partitioned): they are two cookies
	// of one name, both sent, the older often first. The session is the first
	// of them that names one, never simply the first sent: a stale cookie in
	// front would otherwise sign nobody in, whatever the browser was just given.
	var s *runtime.Record
	hash, ok := "", false
	for _, c := range rq.r.Cookies() {
		if c.Name != sessionCookie || len(c.Value) != 64 {
			continue
		}
		hash = tokenHash(c.Value)
		if s, ok = a.sessionFor(rq.ctx(), hash); ok {
			break
		}
	}
	if !ok {
		return
	}
	rec, err := a.auth.Load(rq.ctx(), s.Int("principal_id"))
	if err != nil {
		return
	}
	rq.p = a.principal(rec)
	rq.session = hash
}

// principal is who an account's record makes its holder: an admin when the
// configuration names their login (an owner, level 0), when the model's
// auth class marks them one (level 1), or when they were added on the
// Admins page (the level given there) — the most authority of those.
func (a *App) principal(rec *runtime.Record) *runtime.Principal {
	p := runtime.PrincipalFor(rec)
	if p.Admin {
		p.Level = 1
	}
	if a.auth == nil || p.Guest {
		return p
	}
	if level, ok := a.dataAdmins(context.Background())[rec.ID()]; ok && (!p.Admin || level < p.Level) {
		p.Admin, p.Level = true, level
	}
	if a.admins[strings.ToLower(rec.String(a.auth.Class.Auth.Login))] {
		p.Admin, p.Level = true, 0
	}
	return p
}

func (a *App) cookiePath() string {
	if a.cfg.BasePath == "" {
		return "/"
	}
	return a.cfg.BasePath + "/"
}

// ---- CSRF (double-submit cookie) ----

func (a *App) ensureCSRF(rq *request) {
	if c, err := rq.r.Cookie(csrfCookie); err == nil && len(c.Value) == 64 {
		rq.csrf = c.Value
		return
	}
	rq.csrf = randomToken()
	a.setCSRFCookie(rq)
}

func (a *App) setCSRFCookie(rq *request) {
	http.SetCookie(rq.w, a.cookie(&http.Cookie{Name: csrfCookie, Value: rq.csrf, Path: a.cookiePath(), HttpOnly: true,
		Secure: a.cfg.SecureCookies, SameSite: http.SameSiteLaxMode}))
}

// cookie is c as the app sets it: as it is, or, for an app shown in another
// site's frame (FramedBy), as a browser asks of a framed site — SameSite=None,
// Secure whatever secure_cookies says, and Partitioned.
func (a *App) cookie(c *http.Cookie) *http.Cookie {
	if len(a.cfg.FramedBy) > 0 {
		return webux.FramedCookie(c)
	}
	return c
}

func (a *App) checkCSRF(rq *request, submitted string) bool {
	if len(submitted) != 64 {
		return false
	}
	// any cookie of the name (the browser may hold it twice: resolveSession)
	match := 0
	for _, c := range rq.r.Cookies() {
		if c.Name == csrfCookie && len(c.Value) == 64 {
			match |= subtle.ConstantTimeCompare([]byte(c.Value), []byte(submitted))
		}
	}
	return match == 1
}

// ---- rate limiting for login / sign-up / uploads ----

type limiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func newLimiter() *limiter { return &limiter{hits: map[string][]time.Time{}} }

// allow records a hit for key and reports whether it is within n per window.
func (l *limiter) allow(key string, n int, window time.Duration) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	cut := now.Add(-window)
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= n {
		l.hits[key] = kept
		return false
	}
	l.hits[key] = append(kept, now)
	if len(l.hits) > 10000 { // bound memory under abuse
		for k, v := range l.hits {
			if len(v) == 0 || v[len(v)-1].Before(cut) {
				delete(l.hits, k)
			}
		}
	}
	return true
}

func (a *App) clientIP(r *http.Request) string {
	if a.cfg.ClientIP != nil {
		if ip := a.cfg.ClientIP(r); ip != "" {
			return ip
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func (a *App) rateLimited(rq *request, action string, n int, window time.Duration) bool {
	return !a.limiter.allow(action+"|"+a.clientIP(rq.r), n, window)
}

// origin is a URL's scheme and host ("" for one without both).
func origin(u string) string {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || p.Scheme == "" || p.Host == "" {
		return ""
	}
	return p.Scheme + "://" + p.Host
}

// videoHosts are the players formatted text's videos are drawn from
// (value.EmbedURL: YouTube's without its cookies, and Vimeo's).
const videoHosts = "https://www.youtube-nocookie.com https://player.vimeo.com"

// amazonPayHosts are what Amazon Pay's checkout needs on the page: its
// script (one host per region) in a frame of its own, and Amazon's pages.
const amazonPayHosts = "https://static-na.payments-amazon.com https://static-eu.payments-amazon.com https://static-fe.payments-amazon.com https://*.payments-amazon.com https://*.amazon.com https://*.amazon.co.uk https://*.amazon.de https://*.amazon.fr https://*.amazon.it https://*.amazon.es https://*.amazon.co.jp"

// csp is the page's Content Security Policy: the app's own origin alone —
// pictures also from its media library (MediaPublic) and its image_hosts —
// and, while Amazon Pay is a processor in use at the payment listener, live
// and open (ticked and given its keys on Payment Checkout), Amazon Pay's
// hosts for its button. No page may frame the app's, but those of FramedBy.
func (a *App) csp() string {
	p := a.cspAlone()
	if a.googleTagOn() { // the Google tag's hosts, only while the tag is on (google.go)
		p = withGoogleTag(p)
	}
	if len(a.cfg.FramedBy) == 0 {
		return p
	}
	return strings.Replace(p, "frame-ancestors 'none'", "frame-ancestors "+strings.Join(a.cfg.FramedBy, " "), 1)
}

func (a *App) cspAlone() string {
	img := "img-src 'self' data:"
	if o := origin(a.cfg.MediaPublic); o != "" {
		img += " " + o
	}
	for _, h := range a.man.ImageHosts {
		if h = strings.TrimSpace(h); h != "" {
			img += " " + h
		}
	}
	for _, name := range a.payListenerNames() {
		if !a.outletOpen(name) || a.payMode(name) != "live" {
			continue
		}
		for _, pv := range a.payProviders(name) {
			if pv.Kind == "amazonpay" {
				return "default-src 'self'; " + img + " " + amazonPayHosts + "; style-src 'self'; script-src 'self' " + amazonPayHosts +
					"; frame-src " + videoHosts + " " + amazonPayHosts + "; connect-src 'self' " + amazonPayHosts + "; form-action 'self' " + amazonPayHosts + "; frame-ancestors 'none'; base-uri 'none'"
			}
		}
	}
	return "default-src 'self'; " + img + "; style-src 'self'; script-src 'self'; frame-src " + videoHosts + "; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
}

// How soon a settle that failed is tried again, doubling up to the most.
var (
	settleRetryFirst = 30 * time.Second
	settleRetryMax   = 10 * time.Minute
)

// settleUntilDone runs try until it succeeds or ctx ends, waiting first, then
// twice as long each time, up to most, between attempts.
func settleUntilDone(ctx context.Context, try func() error, log *slog.Logger, first, most time.Duration) {
	wait := first
	for {
		err := try()
		if err == nil {
			return
		}
		log.Error("view indexes and kept values: not settled; lists read through their join classes until they are", "error", err, "retry_in", wait.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		if wait *= 2; wait > most {
			wait = most
		}
	}
}
