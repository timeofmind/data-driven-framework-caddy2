package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// The admin area every app has: the server's own sections and the app's,
// named in admin.yaml beside app.yaml (or, without one, its pages under
// /admin/). Until the admin package's menu takes their place, the list of
// the sections is kept here; each section is a package's page.

// mediaPath is the media package's page (packages/media).
const mediaPath = "/admin/media"

// dnsPath is the dns package's page: DNS, where the routing names a
// cloudflare listener.
const dnsPath = "/admin/dns"

// agentPath is the agent package's page: Sales Agent, where a page has the
// overlay and the routing names a language model.
const agentPath = "/admin/agent"

// signinPath is the signin package's page: Sign-in, where the routing names
// a signin listener.
const signinPath = "/admin/sign-in"

// checkoutPath is the commerce package's page: Payment Checkout, where the app
// takes payments.
const checkoutPath = "/admin/checkout"

// googlePath is Stats → Google, the google package's page.
const googlePath = "/admin/stats/google"

// AdminSection is one section of the admin area, from admin.yaml. Level,
// when given, keeps the section to admins whose authority level is lower
// than it (a lower number is more authority; owners are 0). An entry at
// the path of one of the server's own sections sets that section's level.
type AdminSection struct {
	Label string `yaml:"label"`
	Path  string `yaml:"path"`
	Level int    `yaml:"level"`
	// Roles: the accounts of these roles (auth: role) have the section too,
	// with the admin area's menu of what their roles reach.
	Roles []string `yaml:"roles"`
}

type adminFile struct {
	Sections []AdminSection `yaml:"sections"`
}

// loadAdminSections reads <dir>/admin.yaml: the app's own sections, in
// order, after the server's (Services, Media, Admins — the Admins page at
// adminsAt —, Specification at specAt, and the Data Manager; the menu has Services, as Service
// Configuration, and the Data Manager under Advanced: adminNav). Without the file, the app's pages whose path is under /admin/
// are its sections, in page order, each with its page's level.
func loadAdminSections(dir string, pages *ux.Site, mediaAt, adminsAt, specAt, signinAt, protectAt, dnsAt, checkoutAt, agentAt, lookAt, dataAt, statsAt, waitingAt, logsAt, googleAt string) ([]ux.Anchor, error) {
	out := []ux.Anchor{{Label: "Services", URL: servicesPath, Level: servicesLevel}}
	if checkoutAt != "" { // the routing names a payment listener
		out = append(out, ux.Anchor{Label: "Payment Checkout", URL: checkoutAt, Level: servicesLevel})
	}
	if agentAt != "" { // the agent package's page
		out = append(out, ux.Anchor{Label: "Sales Agent", URL: agentAt, Level: servicesLevel})
	}
	if lookAt != "" { // the frame is the framework's: its look is the owner's to turn
		out = append(out, ux.Anchor{Label: "Look & Feel", URL: lookAt, Level: servicesLevel})
	}
	if mediaAt != "" { // the hosting gives the media library (the media package)
		out = append(out, ux.Anchor{Label: "Media", URL: mediaAt})
	}
	out = append(out, ux.Anchor{Label: "Admins", URL: adminsAt, Level: adminsLevel},
		ux.Anchor{Label: "Specification", URL: specAt, Level: servicesLevel}) // what the app is to do: the owners' and level 1's, as its keys are
	if signinAt != "" { // the signin package's page
		out = append(out, ux.Anchor{Label: "Sign-in", URL: signinAt, Level: servicesLevel}) // keys, like Services
	}
	if protectAt != "" { // the app is behind an edge with the bot defence
		out = append(out, ux.Anchor{Label: "Bot Protection", URL: protectAt, Level: servicesLevel})
	}
	if dnsAt != "" { // the routing names a zone the server keeps
		out = append(out, ux.Anchor{Label: "DNS", URL: dnsAt, Level: servicesLevel})
	}
	if dataAt != "" { // under Advanced in the menu (adminNav)
		out = append(out, ux.Anchor{Label: "Data Manager", URL: dataAt, Level: dataLevel})
	}
	if statsAt != "" { // under Stats in the menu (adminNav): every admin's unless admin.yaml says
		out = append(out, ux.Anchor{Label: "Server", URL: statsAt})
	}
	if waitingAt != "" { // under Stats; what is dropped is not sent, and the saves name people's records: the Services level
		out = append(out, ux.Anchor{Label: "Waiting saves", URL: waitingAt, Level: servicesLevel})
	}
	if googleAt != "" { // the google package's page; under Stats. Every admin sees the figures
		out = append(out, ux.Anchor{Label: "Google", URL: googleAt})
	}
	if logsAt != "" { // the routing names a log store; under Advanced. Its lines can hold people's details
		out = append(out, ux.Anchor{Label: "Logs", URL: logsAt, Level: servicesLevel})
	}
	own := len(out)
	b, err := os.ReadFile(filepath.Join(dir, "admin.yaml"))
	switch {
	case err == nil:
		var f adminFile
		dec := yaml.NewDecoder(strings.NewReader(string(b)))
		dec.KnownFields(true)
		if err := dec.Decode(&f); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("admin.yaml: %w", err)
		}
		for i, s := range f.Sections {
			if s.Level < 0 || s.Level > maxAdminLevel+1 {
				return nil, fmt.Errorf("admin.yaml: section %d: level is 1 to %d (0 or absent: any admin)", i+1, maxAdminLevel+1)
			}
			server := false
			for k := 0; k < own; k++ {
				if out[k].URL == strings.TrimRight(s.Path, "/") {
					out[k].Level, server = s.Level, true // the server's own: its level alone is the app's to say
				}
			}
			if server {
				if len(s.Roles) > 0 {
					return nil, fmt.Errorf("admin.yaml: section %d (%s) is the server's own, an admins' tool: it takes no roles", i+1, s.Path)
				}
				continue
			}
			for _, r := range s.Roles {
				if strings.TrimSpace(r) == "" {
					return nil, fmt.Errorf("admin.yaml: section %d: a role is a name", i+1)
				}
			}
			if s.Label == "" || !strings.HasPrefix(s.Path, "/") {
				return nil, fmt.Errorf("admin.yaml: section %d needs a label and a path starting with /", i+1)
			}
			out = append(out, ux.Anchor{Label: s.Label, URL: strings.TrimRight(s.Path, "/"), Level: s.Level, Roles: s.Roles})
		}
	case errors.Is(err, os.ErrNotExist):
		if pages != nil {
			for _, p := range pages.Pages {
				if !strings.HasPrefix(p.Path, "/admin/") || strings.Contains(p.Path, "{") || p.Shared || p.ForClass != "" { // a class's page: the Data Manager's links reach it
					continue
				}
				if pth := strings.TrimRight(p.Path, "/"); pth == servicesPath || pth == diagramsPath || pth == adminsPath || pth == specPath || pth == signinPath || pth == protectPath || pth == dnsPath || pth == checkoutPath || pth == agentPath || pth == lookPath || pth == dataPath || pth == statsServerPath || pth == waitingPath || pth == logsPath || pth == googlePath || pth == mediaPath {
					continue // the app's own page there is reached by its own links
				}
				out = append(out, ux.Anchor{Label: p.LabelText(), URL: strings.TrimRight(p.Path, "/"), Level: p.Level})
			}
		}
	default:
		return nil, err
	}
	return out, nil
}

// sortedAnchors is for tests: the sections by label.
func sortedAnchors(in []ux.Anchor) []string {
	out := make([]string, 0, len(in))
	for _, a := range in {
		out = append(out, a.Label+" "+a.URL)
	}
	sort.Strings(out)
	return out
}

// adminSectionShown has the DNS section in a live app's menu from the start:
// the page is where a zone is set up. A staging copy, which keeps no DNS (its
// cloudflare listener is held), has it only once a zone is reached.
func (a *App) adminSectionShown(u string) bool {
	return a.dnsPath == "" || u != a.dnsPath || a.cfg.Staging == "" || a.dnsReached(context.Background()) != ""
}

// dnsReached is the zone the dns package last found its token reaches ("":
// none).
func (a *App) dnsReached(ctx context.Context) string {
	h, err := a.Reg.Class("DdDnsZone")
	if err != nil {
		return ""
	}
	recs, err := h.List(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("ok", true)}, Limit: 1})
	if err != nil || len(recs) == 0 {
		return ""
	}
	return recs[0].String("zone")
}
