package app

import (
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// The Data Manager is the admin package's pages (/admin/data and a page for
// each class); the handler only names it in the admin navigation, under
// Advanced, until the navigation is the admin package's too.

const (
	// diagramsPath: the app's diagrams, the admin package's pages, reached
	// from the Specification.
	diagramsPath = "/admin/diagrams"
	dataPath     = "/admin/data"
	specPath     = "/admin/specification" // the admin package's Specification
	// dataLevel is the authority the Data Manager asks for: owners (level 0).
	dataLevel = 1
)

// adminNav is the admin area's navigation from its sections: the same, with
// what is the server's own plumbing rather than the application's — Service
// Configuration, the Specification (with its link to the app's diagrams),
// the Data Manager and Logs — under Advanced, a menu at the
// end, and the Stats pages (Server, and Google where the app has it) under
// Stats, before it.
func adminNav(sections []ux.Anchor, specAt, dataAt, statsAt, waitingAt, logsAt, googleAt string) []ux.Anchor {
	var nav, advanced, stats []ux.Anchor
	for _, s := range sections {
		switch {
		case s.URL == servicesPath:
			if s.Label == "Services" {
				s.Label = "Service Configuration" // as its page is headed
			}
			advanced = append([]ux.Anchor{s}, advanced...) // first in the menu
		case (specAt != "" && s.URL == specAt) || (dataAt != "" && s.URL == dataAt) || (logsAt != "" && s.URL == logsAt):
			advanced = append(advanced, s)
		case (statsAt != "" && s.URL == statsAt) || (waitingAt != "" && s.URL == waitingAt) || (googleAt != "" && s.URL == googleAt):
			stats = append(stats, s)
		default:
			nav = append(nav, s)
		}
	}
	if len(stats) > 0 { // a menu of its own, as Advanced is (stats.go)
		nav = append(nav, ux.Anchor{Label: "Stats", URL: stats[0].URL, Level: stats[0].Level, Sub: stats})
	}
	if len(advanced) > 0 {
		nav = append(nav, ux.Anchor{Label: "Advanced", URL: advanced[0].URL, Level: advanced[0].Level, Sub: advanced})
	}
	return nav
}
