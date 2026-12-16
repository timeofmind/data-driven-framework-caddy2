package app

import (
	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// Data Manager: the admin page every app has, under Advanced in the admin
// navigation, where an admin reaches any one record the app holds — the
// model's record types with their fields, a record found by a unique value
// (looked up in the node's unique index) and changed in a form. The page is
// the framework's (web-ux's Site.DataManager); the server says who may open
// it and which classes it shows: the app's, not the framework's own
// (sessions, sealed service settings, the admins).
//
// It reads and writes every record whoever owns it, so it is the owners'
// alone unless admin.yaml gives its path another level.

const (
	dataPath      = "/admin/data"
	dataPathTaken = "/admin/_data" // when the app has its own page at dataPath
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

func (a *App) dataAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.dataPath); !ok {
		return err
	}
	var classes []*model.Class
	for _, c := range a.Reg.Model.ConcreteClasses() {
		if !frameworkClass(c.Name) {
			classes = append(classes, c)
		}
	}
	// the tool asks the section's authority again itself: it is not this check alone that keeps it
	return a.site.DataManager(a.webRequest(rq), a.dataPath, classes, a.sectionLevel(a.dataPath))
}
