package app

import (
	"fmt"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// frameworkClass reports whether a class is the framework's own.
func frameworkClass(name string) bool {
	return strings.HasPrefix(name, "Framework") || name == model.SessionClass
}

const timeLayout = "2006-01-02 15:04:05"

// noFrameworkViews refuses a page that shows a class of the framework's own:
// its sessions, its admins' sign-in links, the stored service settings. They
// are the server's records, served by its own admin pages alone; the model
// lets any signed-in person read them (it has no narrower word), so no page
// of an app's may put them on show.
func noFrameworkViews(site *ux.Site) error {
	if site == nil {
		return nil
	}
	for _, p := range site.Pages {
		for _, v := range p.Views {
			if v.Data != nil && frameworkClass(v.Data.Class) {
				return fmt.Errorf("page %s: view %s shows %s, a class of the framework's own: an app's pages cannot", p.Name, v.Name, v.Data.Class)
			}
		}
	}
	return nil
}
