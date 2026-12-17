package app

import (
	"fmt"
	"time"

	webux "github.com/timeofmind/data-driven-framework-go/web-ux"
)

// noticeAfter is how long a destination must have refused an entry before
// the admin area says so.
var noticeAfter = time.Minute

// waitingPath is the admin package's Stats → Waiting saves, where a notice
// leads.
const waitingPath = "/admin/stats/waiting"

// adminNotices is what every page of the admin area tells its admins:
// a listener that keeps refusing an entry of the change log, as soon as it
// has gone on for a minute (it was once seen only in the server's log). It
// is said of what the listener does and of what it takes
// (docs/listener-backlog.md in the framework): for a source (a database), saved
// changes that are not stored — nothing is lost, but the pages, drawn from
// what the database holds once the server starts again, would be without
// them; for any other listener (mail, a service), what it has not been able
// to send. The changes named are the part the listener takes, and what is
// said to wait behind it is what it will act on — not every save since.
func (a *App) adminNotices() []webux.AdminNotice {
	var out []webux.AdminNotice
	see := func(text, linkText string) webux.AdminNotice {
		return webux.AdminNotice{Text: text, Link: a.url(waitingPath), LinkText: linkText}
	}
	for _, s := range a.Reg.StuckEntries() {
		if time.Since(s.Since) < noticeAfter {
			continue // a moment's trouble mends itself
		}
		forText := humanDuration(time.Since(s.Since).Round(time.Second))
		if s.Source {
			behind := ""
			switch {
			case s.Behind == 1:
				behind = " One more change waits for it."
			case s.Behind > 1:
				behind = fmt.Sprintf(" %d more changes wait for it.", s.Behind)
			}
			out = append(out, see(fmt.Sprintf("Saved changes are not reaching the database “%s”. For %s it has refused a change (%s): %s.%s Nothing is lost — they are kept in the change log and stored once this is put right — but until then they are not in the database, and would go missing from the pages if the server restarted. Tell whoever runs this server.",
				s.Listener, forText, s.Changes, s.Error, behind), "See what waits"))
			continue
		}
		what := s.Listener
		if s.Type != "" {
			what = fmt.Sprintf("%s (%s)", s.Listener, s.Type)
		}
		behind := " Nothing else waits for it."
		switch {
		case s.Behind == 1:
			behind = " One more waits for it."
		case s.Behind > 1:
			behind = fmt.Sprintf(" %d more wait for it.", s.Behind)
		}
		out = append(out, see(fmt.Sprintf("“%s” has not been able to send for %s (%s): %s.%s It is tried again later; nothing is lost — it is sent once this is put right.",
			what, forText, s.Changes, s.Error, behind), "See what waits, retry it or drop it"))
	}
	if n := len(a.Reg.ParkedEntries()); n > 0 {
		what := "One save could not be sent to a listener and was set aside (parked)."
		if n > 1 {
			what = fmt.Sprintf("%d saves could not be sent to a listener and were set aside (parked).", n)
		}
		out = append(out, see(what, "Replay or drop them"))
	}
	return out
}
