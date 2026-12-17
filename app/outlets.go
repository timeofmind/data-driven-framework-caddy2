package app

import (
	"fmt"
	"time"

	"github.com/timeofmind/data-driven-framework-go/ux"
)

// resetOffered reports whether the app offers to reset a forgotten password:
// the accounts package's /forgot, there where the app routes mail. The
// handler's own pages (an admin's sign-in, a provider's join) link to it.
func resetOffered(pages *ux.Site) bool {
	p, _ := pages.Match("/forgot")
	return p != nil
}

// outletOpen reports whether a listener of the routing is a destination
// that is open: one a question can be put to (Registry.Ask).
func (a *App) outletOpen(name string) bool {
	st, ok := a.Reg.Listeners()[name]
	return ok && st.Destination
}

func humanDuration(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%d days", int(d.Hours()/24))
	case d >= 2*time.Hour:
		return fmt.Sprintf("%d hours", int(d.Hours()))
	case d >= time.Hour:
		return "an hour"
	case d >= 2*time.Minute:
		return fmt.Sprintf("%d minutes", int(d.Minutes()))
	}
	return d.String()
}

// resetClassOK checks the configured class at start: it exists, belongs to
// the auth class and has the slots the flow needs.
