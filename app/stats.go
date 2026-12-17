package app

import (
	"sort"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

// Stats → Server, Stats → Waiting saves and Advanced → Logs are the
// framework's admin package's pages (its docs/stats.md); their paths are
// named here for the admin menu, until the menu is the package's too.

const (
	statsPath       = "/admin/stats" // the menu's own address: its first page
	statsServerPath = "/admin/stats/server"
	waitingPath     = "/admin/stats/waiting"
	logsPath        = "/admin/logs" // there when the app has a log store
)

// logsListenerName is the routing's logs listener: an elasticsearch listener
// that adds to a stream — the one named logs, else the first by name. "":
// the app has no log store, and so no Logs in the menu (the admin package
// names the same listener by its role).
func logsListenerName(reg *runtime.Registry) string {
	if reg.Routing == nil {
		return ""
	}
	var names []string
	for name, cfg := range reg.Routing.Listeners {
		if cfg.Type == "elasticsearch" && strings.TrimSpace(cfg.Settings["role"]) == "append" {
			if name == "logs" {
				return name
			}
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}
