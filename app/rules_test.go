package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/ux"
)

// TestRules covers the schema rules in forms and pages: options narrowed by
// another field (own or through a link), match on relation pickers, enum
// labels, title expressions, when / required_when and class checks.
func TestRules(t *testing.T) {
	a, srv := newTestApp(t)
	ctx := t.Context()
	kits := a.Reg.MustClass("Kit")
	boots, bike := kits.New(map[string]any{"name": "Boots", "mode": "walk"}), kits.New(map[string]any{"name": "Bike", "mode": "cycle"})
	if err := kits.Save(ctx, boots); err != nil {
		t.Fatal(err)
	}
	if err := kits.Save(ctx, bike); err != nil {
		t.Fatal(err)
	}

	b := newBrowser(t, srv)
	b.signup("ann@example.org", "Ann")

	// New form: no mode yet, so every path and kit is offered, with labels and titles.
	_, form, _ := b.get("/c/trips/new")
	for _, want := range []string{"Canal towpath", "Cycleway", "Boots (walk)", "Bike (cycle)", `<option value="">No kit</option>`} {
		if !strings.Contains(form, want) {
			t.Errorf("new trip form should offer %q", want)
		}
	}
	// A walk on a road with the bike is refused on both counts.
	code, body, _ := b.post("/c/trips/new", url.Values{"name": {"Canal"}, "mode": {"walk"}, "path": {"road"}, "kit_id": {itoa(bike.ID())}})
	if code == http.StatusSeeOther || !strings.Contains(body, "must be one of Footpath, Canal towpath") || !strings.Contains(body, "fit the chosen mode") {
		t.Errorf("walk on road with a bike should be refused (%d): %s", code, extractAlert(body))
	}
	trip := mustID(b.create("/c/trips/new", url.Values{"name": {"Canal"}, "mode": {"walk"}, "path": {"towpath"}, "kit_id": {itoa(boots.ID())}}))

	// Edit form: options follow the saved mode — the rest are rendered hidden
	// and disabled, for the browser rules to bring back if the mode changes.
	_, form, _ = b.get("/c/trips/" + itoa(trip) + "/edit")
	if !strings.Contains(form, `value="cycleway" hidden disabled>Cycleway<`) || !strings.Contains(form, `hidden disabled>Bike (cycle)<`) ||
		!strings.Contains(form, `data-dd-m="{&#34;mode&#34;:&#34;cycle&#34;}" hidden disabled>Bike`) || strings.Contains(form, `disabled>Boots (walk)<`) {
		t.Error("edit form for a walk should offer only walking paths and kit")
	}
	if !strings.Contains(form, `data-dd-form="Trip"`) || !strings.Contains(form, `<script src="/_dd/rules.`) {
		t.Error("forms with rules load the rules script")
	}
	src := form[strings.Index(form, `/_dd/rules.`):]
	src = src[:strings.IndexByte(src, '"')]
	code, js, hdr := b.get(src)
	if code != http.StatusOK || !strings.Contains(js, "ddRules.start(") || !strings.Contains(hdr.Get("Cache-Control"), "immutable") ||
		!strings.Contains(hdr.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("rules script: %d %v", code, hdr)
	}
	if code, _, _ := b.get("/_dd/rules.000000000000.js"); code != http.StatusNotFound {
		t.Error("an old rules name is not found")
	}

	// Leg: path options come through the trip; when / required_when; check.
	_, form, _ = b.get("/c/stages/new?trip_id=" + itoa(trip))
	if !strings.Contains(form, `<option value="effort" selected>`) {
		t.Error("a walk's new stage should default to effort (default_expr through the trip)")
	}
	if !strings.Contains(form, `hidden disabled>Road<`) || strings.Contains(form, `disabled>Canal towpath<`) ||
		!strings.Contains(form, `data-dd-given="{&#34;trip_mode&#34;:&#34;walk&#34;}"`) {
		t.Error("a stage of a walk should offer only walking paths, and be given the trip's mode")
	}
	code, body, _ = b.post("/c/stages/new?trip_id="+itoa(trip), url.Values{"trip_id": {itoa(trip)}, "by": {"time"}, "effort": {"7"}})
	if code == http.StatusSeeOther || !strings.Contains(body, "is required") || !strings.Contains(body, "Give the stage") {
		t.Errorf("timed leg without minutes or distance should be refused (%d): %s", code, extractAlert(body))
	}
	stage := mustID(b.create("/c/stages/new?trip_id="+itoa(trip), url.Values{"trip_id": {itoa(trip)}, "km": {"3"}, "by": {"time"}, "minutes": {"40"}, "effort": {"7"}}))
	rec, err := a.Reg.MustClass("Stage").Load(ctx, stage)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Values["effort"] != nil || rec.Int("minutes") != 40 {
		t.Errorf("effort should be cleared for a timed leg: %v", rec.Values)
	}
	_, page, _ := b.get("/c/stages/" + itoa(stage))
	if strings.Contains(page, "Effort") || !strings.Contains(page, "Minutes") {
		t.Error("leg page should show minutes, not effort")
	}
}

// TestCalendarRanges: a multi-day meet shows on each of its days in its own
// calendar; it isn't on its creator's personal calendar (which doesn't show
// meets), where an entry — dated through its link to the meet — shows instead.
func TestCalendarRanges(t *testing.T) {
	_, srv := newTestApp(t)
	b := newBrowser(t, srv)
	b.signup("ann@example.org", "Ann")
	meet := mustID(b.create("/c/meets/new", url.Values{"name": {"Coast relays"}, "start_date": {"2027-03-12"}, "end_date": {"2027-03-14"}}))
	_, cal, _ := b.get("/c/meets/calendar?month=2027-03")
	if es := calEntries(t, cal); len(es) != 1 || es[0].Text != "Coast relays" || es[0].Cell != "2027-03-12" || es[0].Days != 3 {
		t.Errorf("a three-day meet should cover three days from the 12th: %+v", es)
	}
	_, mine, _ := b.get("/calendar?month=2027-03")
	if strings.Contains(mine, "Coast relays") {
		t.Error("adding a meet must not put it on your own calendar")
	}
	entry := mustID(b.create("/c/meet-entries/new?meet_id="+itoa(meet), url.Values{"meet_id": {itoa(meet)}}))
	_, mine, _ = b.get("/calendar?month=2027-03")
	if es := calEntries(t, mine); len(es) != 1 || es[0].Text != "Coast relays (entered)" || es[0].Days != 3 {
		t.Errorf("an entry covers each day of its meet: %+v", es)
	}
	if _, page, _ := b.get("/c/meet-entries/" + itoa(entry)); !strings.Contains(page, "<h1>Coast relays</h1>") {
		t.Error("an entry's page is titled by its meet (title through the link)")
	}
	if _, list, _ := b.get("/c/meet-entries"); !strings.Contains(list, "Coast relays") {
		t.Error("entries are listed by their meet's name")
	}
}

// TestReschedule: entries the viewer may edit, of a class the calendar lets
// be dragged, can be moved to another day; others can't.
func TestReschedule(t *testing.T) {
	a, srv := newTestApp(t)
	ann := newBrowser(t, srv)
	ann.signup("ann@example.org", "Ann")
	walk := mustID(ann.create("/c/walks/new", url.Values{"day": {"2027-03-10"}, "title": {"Hill loop"}}))
	ann.create("/c/meetups/new", url.Values{"title": {"Sunday stroll"}, "day": {"2027-03-14"}})
	_, cal, _ := ann.get("/calendar?month=2027-03")
	var m []string
	drags := 0
	es := calEntries(t, cal)
	for _, e := range es {
		if e.Record == walk && e.Drag && e.Cell == "2027-03-10" {
			m = []string{"", strconv.Itoa(e.Show)}
		}
		if e.Drag {
			drags++
		}
	}
	if m == nil || !strings.Contains(cal, "/_dd/grid.") || !strings.Contains(cal, `data-dd-view="calendar1"`) {
		t.Fatalf("a walk can be dragged:\n%s", cal)
	}
	if drags != 1 || len(es) != 2 || !strings.Contains(cal, "/_dd/dd.") {
		t.Error("meetups are not draggable on the calendar (no drag in its show), but every entry is a row of the client library")
	}
	// the client library's script (the page's first script is stay.js, on every page)
	_, js, h := ann.get(regexp.MustCompile(`<script src="([^"]*/_dd/dd\.[^"]+)"`).FindStringSubmatch(cal)[1])
	if _, stay, sh := ann.get(regexp.MustCompile(`<script src="([^"]*/_dd/stay\.[^"]+)"`).FindStringSubmatch(cal)[1]); !strings.Contains(stay, "dd-stay") || !strings.Contains(sh.Get("Cache-Control"), "immutable") {
		t.Error("stay.js is on the page and served")
	}
	if !strings.Contains(js, "data-dd-record") || !strings.Contains(h.Get("Cache-Control"), "immutable") {
		t.Error("the script is served, cached for good")
	}
	tok := ann.csrf("/c/walks/new")
	move := "/calendar"
	drag := func(b *browser, tok, date string) (int, string) {
		code, body, _ := b.post(move, url.Values{"_csrf": {tok}, "_view": {"calendar1"}, "_op": {"reschedule"}, "_show": {m[1]},
			"_record": {itoa(walk)}, "_json": {"1"}, "date": {date}})
		return code, body
	}
	code, body := drag(ann, tok, "2027-03-12")
	got, _ := a.Reg.MustClass("Walk").Load(t.Context(), walk)
	if code != http.StatusOK || !strings.Contains(body, "2027-03-12") || got.String("day") != "2027-03-12" {
		t.Errorf("move to the 12th: %d %s %s", code, body, got.String("day"))
	}
	if code, body := drag(ann, tok, "soon"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "must be a date") {
		t.Errorf("a bad date: %d %s", code, body)
	}
	ben := newBrowser(t, srv)
	ben.signup("ben@example.org", "Ben")
	if code, _ := drag(ben, ben.csrf("/c/walks/new"), "2027-03-01"); code == http.StatusOK {
		t.Error("only someone who may edit the walk can move it")
	}
	if _, cal, _ := ben.get("/calendar?month=2027-03"); !strings.Contains(cal, "/_dd/grid.") || !strings.Contains(cal, "/_dd/dd.") || strings.Contains(cal, "grid-hint") {
		t.Error("the calendar component (grid.js) and the library are always there; nothing to move, no drag hint")
	}
}

// TestCalendarFeed: the personal calendar as an iCalendar feed at a private
// URL (the accounts package's) — entries span their meet's days, shared
// listings stay out, a link turned off finds nothing, and an address made
// before the package (its token kept) goes on working.
func TestCalendarFeed(t *testing.T) {
	a, srv := newTestApp(t)
	b := newBrowser(t, srv)
	b.signup("ann@example.org", "Ann")
	meet := mustID(b.create("/c/meets/new", url.Values{"name": {"Coast relays; day, one"}, "start_date": {time.Now().AddDate(0, 1, 0).Format("2006-01-02")},
		"end_date": {time.Now().AddDate(0, 1, 2).Format("2006-01-02")}}))
	b.create("/c/meet-entries/new?meet_id="+itoa(meet), url.Values{"meet_id": {itoa(meet)}})
	if code, _, _ := b.post("/calendar/feed", url.Values{"_view": {"feed_make"}}); code != http.StatusSeeOther {
		t.Fatalf("making the link: %d", code)
	}
	_, page, _ := b.get("/calendar/feed")
	m := regexp.MustCompile(`(http[^"<\s]+(/calendar/feed/[^"<\s/]+\.ics))`).FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("feed page should show the private link:\n%s", page)
	}
	feedPath := m[2]
	anon := newBrowser(t, srv)
	code, ics, hdr := anon.get(feedPath)
	if code != http.StatusOK || !strings.HasPrefix(hdr.Get("Content-Type"), "text/calendar") {
		t.Fatalf("feed: %d %v", code, hdr)
	}
	start := time.Now().AddDate(0, 1, 0).Format("20060102")
	end := time.Now().AddDate(0, 1, 3).Format("20060102")
	for _, want := range []string{"BEGIN:VCALENDAR\r\n", `SUMMARY:Coast relays\; day\, one (entered)` + "\r\n",
		"DTSTART;VALUE=DATE:" + start + "\r\n", "DTEND;VALUE=DATE:" + end + "\r\n", "/c/meet-entries/", "END:VCALENDAR\r\n"} {
		if !strings.Contains(ics, want) {
			t.Errorf("feed missing %q:\n%s", want, ics)
		}
	}
	if strings.Count(ics, "BEGIN:VEVENT") != 1 {
		t.Errorf("only the entry, not the shared meet listing: %d events", strings.Count(ics, "BEGIN:VEVENT"))
	}
	for _, l := range strings.Split(ics, "\r\n") {
		if len(l) > 75 {
			t.Errorf("unfolded line: %q", l)
		}
	}
	// Turned off: the link finds nothing.
	feeds := a.Reg.MustClass("DdCalendarFeed")
	mine, err := feeds.List(context.Background(), runtime.Query{})
	if err != nil || len(mine) != 1 {
		t.Fatalf("ann's feed: %v %v", mine, err)
	}
	if code, body, _ := b.post("/calendar/feed", url.Values{"_view": {"feed_off"}, "_op": {"delete"}, "_record": {itoa(mine[0].ID())}}); code != http.StatusSeeOther {
		t.Fatalf("turning it off: %d %s", code, extractAlert(body))
	}
	if code, _, _ := anon.get(feedPath); code != http.StatusNotFound {
		t.Error("the old link must stop working once turned off")
	}
	// An address made before the package: its token, kept as it was.
	old := strings.Repeat("ab", 32)
	ann := a.Reg.MustClass("Member")
	acc, _ := ann.First(context.Background(), runtime.Query{Where: []runtime.Cond{runtime.Eq("email", "ann@example.org")}})
	if err := feeds.Save(context.Background(), feeds.New(map[string]any{"principal_id": acc.ID(), "token": old})); err != nil {
		t.Fatal(err)
	}
	if code, ics, _ := anon.get("/calendar/feed/" + old + ".ics"); code != http.StatusOK || !strings.Contains(ics, "Coast relays") {
		t.Errorf("an address made before: %d", code)
	}
	if code, _, _ := anon.get("/calendar/feed/" + strings.Repeat("0", 64) + ".ics"); code != http.StatusNotFound {
		t.Error("unknown token")
	}
	if code, _, loc := anon.get("/calendar/feed"); code != http.StatusSeeOther || !strings.Contains(loc.Get("Location"), "/login") {
		t.Errorf("feed page needs sign-in: %d", code)
	}
}

// TestLabelWhen: a stage is a "Segment" on a cycling trip — in the trip's
// section, its add button, the new form, its page and its fields.
func TestLabelWhen(t *testing.T) {
	_, srv := newTestApp(t)
	b := newBrowser(t, srv)
	b.signup("ann@example.org", "Ann")
	ride := mustID(b.create("/c/trips/new", url.Values{"name": {"Ride"}, "mode": {"cycle"}, "path": {"road"}}))
	walk := mustID(b.create("/c/trips/new", url.Values{"name": {"Walk"}, "mode": {"walk"}, "path": {"footpath"}}))
	_, form, _ := b.get("/c/stages/new?trip_id=" + itoa(ride))
	if !strings.Contains(form, "New segment") || !strings.Contains(form, "Km ridden") {
		t.Errorf("new form: title and field label follow the trip")
	}
	seg := mustID(b.create("/c/stages/new?trip_id="+itoa(ride), url.Values{"trip_id": {itoa(ride)}, "km": {"12"}, "by": {"time"}, "minutes": {"30"}}))
	_, page, _ := b.get("/c/trips/" + itoa(ride))
	if !strings.Contains(page, "<h2>Segments</h2>") || !strings.Contains(page, "Add segment") || !strings.Contains(page, `"label":"Km ridden"`) {
		t.Errorf("a cycling trip's section should say Segments / Add segment / Km ridden")
	}
	if !strings.Contains(page, `"label":"Minutes"`) || strings.Contains(page, `"label":"Effort"`) {
		t.Errorf("columns that apply to no row (effort, for a timed segment) are left out")
	}
	_, page, _ = b.get("/c/trips/" + itoa(walk))
	if strings.Contains(page, "Segment") || !strings.Contains(page, "Add stage") {
		t.Errorf("a walk keeps Stages")
	}
	_, page, _ = b.get("/c/stages/" + itoa(seg))
	if !strings.Contains(page, "Segment") || !strings.Contains(page, "Km ridden") {
		t.Errorf("record page uses the context labels")
	}
}

// TestMoveToPosition: an ordered list (sequence) shows its numbers, adds at
// the end, and a row can be moved to another position.
func TestMoveToPosition(t *testing.T) {
	a, srv := newTestApp(t)
	b := newBrowser(t, srv)
	b.signup("ann@example.org", "Ann")
	walk := mustID(b.create("/c/trips/new", url.Values{"name": {"Walk"}, "mode": {"walk"}, "path": {"footpath"}}))
	for _, km := range []string{"9", "1", "2"} {
		b.create("/c/stages/new?trip_id="+itoa(walk), url.Values{"trip_id": {itoa(walk)}, "km": {km}, "by": {"time"}, "minutes": {"10"}})
	}
	_, page, _ := b.get("/c/trips/" + itoa(walk))
	if !strings.Contains(page, `"label":"#"`) || strings.Contains(page, "at position") {
		t.Fatalf("an ordered list shows # and adds at the end only")
	}
	rows, _ := a.Reg.MustClass("Stage").List(t.Context(), runtime.Query{Where: []runtime.Cond{runtime.Eq("trip_id", walk)}, OrderBy: "n asc"})
	order := func() string {
		rows, _ := a.Reg.MustClass("Stage").List(t.Context(), runtime.Query{Where: []runtime.Cond{runtime.Eq("trip_id", walk)}, OrderBy: "n asc"})
		var got []string
		for _, r := range rows {
			got = append(got, fmt.Sprintf("%d:%g", r.Int("n"), r.Values["km"]))
		}
		return strings.Join(got, " ")
	}
	if got := order(); got != "1:9 2:1 3:2" {
		t.Errorf("new rows go at the end: %v", got)
	}

	// Moving: the row's page offers positions 1–3; moving 1 to 3 closes up.
	first := rows[0].ID()
	stagePage := "/c/stages/" + itoa(first)
	_, page, _ = b.get(stagePage)
	if !strings.Contains(page, "Move to position") || !strings.Contains(page, `"Value":1,"Max":3,"Label":"Move to position"`) {
		t.Fatalf("a row of an ordered list offers to move it:\n%s", page)
	}
	tok := b.csrf(stagePage)
	move := func(b *browser, tok, pos string) (int, string) {
		code, _, loc := b.post(stagePage, url.Values{"_csrf": {tok}, "_view": {"detail1"}, "_op": {"move"}, "_position": {pos}})
		return code, loc
	}
	code, loc := move(b, tok, "3")
	if code != http.StatusSeeOther || loc != "/c/trips/"+itoa(walk) || order() != "1:1 2:2 3:9" {
		t.Errorf("move 1 to 3: %d %q %s", code, loc, order())
	}
	if code, _ := move(b, tok, "4"); code != http.StatusBadRequest || order() != "1:1 2:2 3:9" {
		t.Errorf("out of range: %d %s", code, order())
	}
	other := newBrowser(t, srv)
	other.signup("bob@example.org", "Bob")
	if code, _ := move(other, other.csrf("/c/trips/new"), "1"); code == http.StatusSeeOther || order() != "1:1 2:2 3:9" {
		t.Errorf("only someone who may edit it can move it: %d %s", code, order())
	}
}

// calEntries is the entries a page's calendar (or grid) is drawn from: the
// data its client component reads.
func calEntries(t *testing.T, page string) []ux.GridEntry {
	t.Helper()
	_, rest, ok := strings.Cut(page, "data-dd-data>")
	body, _, ok2 := strings.Cut(rest, "</script>")
	if !ok || !ok2 {
		t.Fatalf("no calendar data:\n%s", page)
	}
	var d ux.GridClient
	if err := json.Unmarshal([]byte(body), &d); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	return d.Entries
}
