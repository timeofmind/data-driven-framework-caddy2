package app

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/timeofmind/data-driven-framework-go/runtime"
)

func writeSpec(t *testing.T, dir, name, text string) {
	t.Helper()
	p := filepath.Join(dir, "spec", name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// keptSpec is the text of a saved version as the app's data holds it.
func keptSpec(t *testing.T, a *App, number string) string {
	t.Helper()
	st, err := a.specStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, text, err := st.version(number)
	if err != nil {
		t.Fatalf("version %s: %v", number, err)
	}
	return text
}

const builtSpec = "# Walk Club\n\nMembers log the walks they take.\n\n- A walk has a date\n- A walk has a route\n\nOfficers approve each walk.\n"

// The Specification page: the app's spec/business-logic.md is what the app
// was built from; an admin edits the text in a plain form, each save is kept
// as a version in the app's data, and the page says when the text has moved
// on from the file and what changed. Saving changes that document alone.
func TestSpecificationPage(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	writeSpec(t, dir, "business-logic.md", builtSpec)
	writeSpec(t, dir, "implementation.md", "# How it is built\n\nA walk is a `Route` record.\n")
	key := []byte("0123456789abcdef0123456789abcdef")
	a, srv := newServicesApp(t, dir, key)
	owner, bea, cat := newBrowser(t, srv), newBrowser(t, srv), newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	bea.signup("bea@example.com", "Bea")
	cat.signup("cat@example.com", "Cat")

	// Not an admin, or not signed in: no page, and no save.
	if code, _, _ := bea.get("/admin/specification"); code != http.StatusForbidden {
		t.Fatalf("a member at the page: %d", code)
	}
	if code, _, _ := bea.post("/admin/specification", url.Values{"_csrf": {bea.csrf("/")}, "action": {"save"}, "text": {"mine now"}}); code != http.StatusForbidden {
		t.Fatalf("a member saving: %d", code)
	}
	if code, _, h := newBrowser(t, srv).get("/admin/specification"); code != http.StatusSeeOther || !strings.Contains(h.Get("Location"), "/login") {
		t.Fatalf("a stranger at the page: %d %s", code, h.Get("Location"))
	}
	// An admin of too little authority (level 3; the page asks what Services does) is sent on, and may not save.
	if code, _, _ := owner.post("/admin/admins", url.Values{"_view": {"admins_add"}, "login": {"cat@example.com"}, "level": {"3"}}); code != http.StatusSeeOther {
		t.Fatalf("adding cat: %d", code)
	}
	if code, _, h := cat.get("/admin/specification"); code != http.StatusSeeOther || h.Get("Location") != "/admin/media" {
		t.Fatalf("a level-3 admin at the page: %d %s", code, h.Get("Location"))
	}
	if code, _, _ := cat.post("/admin/specification", url.Values{"_csrf": {cat.csrf("/admin/media")}, "action": {"save"}, "text": {"mine now"}}); code != http.StatusForbidden {
		t.Fatalf("a level-3 admin saving: %d", code)
	}
	if _, body, _ := cat.get("/admin/media"); strings.Contains(body, ">Specification</a>") {
		t.Fatalf("a level-3 admin's navigation has the page:\n%s", body)
	}

	// Read: the file, drawn from its Markdown, in the admin navigation; nothing edited yet.
	code, body, _ := owner.get("/admin/specification")
	if code != http.StatusOK || !strings.Contains(body, "<h2>Walk Club</h2>") || !strings.Contains(body, "<li>A walk has a date") || !strings.Contains(body, "As the app was built") {
		t.Fatalf("the page from the file: %d\n%s", code, body)
	}
	if !strings.Contains(body, `<a href="/admin/specification" class="active">Specification</a>`) || strings.Contains(body, "has been edited since") || strings.Contains(body, "view=changes") {
		t.Fatalf("the page before any edit:\n%s", body)
	}
	if strings.Contains(body, "<script>") || strings.Contains(body, " style=") {
		t.Fatalf("the page has inline script or style:\n%s", body)
	}
	// The sister file, read-only, on its own tab.
	if code, body, _ := owner.get("/admin/specification?view=implementation"); code != http.StatusOK || !strings.Contains(body, "<h2>How it is built</h2>") || !strings.Contains(body, "<code>Route</code>") || strings.Contains(body, "<textarea") {
		t.Fatalf("the implementation tab: %d\n%s", code, body)
	}
	// Edit: one textarea with the whole text, a plain form.
	code, body, _ = owner.get("/admin/specification?view=edit")
	if code != http.StatusOK || !strings.Contains(body, `<form method="post" action="/admin/specification"`) || !strings.Contains(body, "Members log the walks they take.\n\n- A walk has a date") || !strings.Contains(body, `name="_csrf"`) || !strings.Contains(body, ">Cancel</a>") {
		t.Fatalf("the form: %d\n%s", code, body)
	}
	save := func(b *browser, text string) (int, string, string) {
		return b.post("/admin/specification", url.Values{"action": {"save"}, "text": {text}})
	}
	// Without the page's token nothing is saved.
	if code, _, _ := owner.post("/admin/specification", url.Values{"_csrf": {strings.Repeat("0", 64)}, "action": {"save"}, "text": {"x"}}); code != http.StatusForbidden {
		t.Fatalf("a save without the token: %d", code)
	}
	// Saved as it is: no version. Empty, or too long: refused and said, the text kept in the form.
	if code, _, loc := save(owner, strings.ReplaceAll(builtSpec, "\n", "\r\n")); code != http.StatusSeeOther || loc != "/admin/specification?saved=same" {
		t.Fatalf("saving the text unchanged: %d %s", code, loc)
	}
	if code, body, _ := save(owner, "  \n"); code != http.StatusOK || !strings.Contains(body, `class="alert"`) {
		t.Fatalf("saving nothing: %d", code)
	}
	if code, body, _ := save(owner, "long "+strings.Repeat("x", maxSpecBytes)); code != http.StatusOK || !strings.Contains(body, `class="alert"`) || !strings.Contains(body, "long xxxx") {
		t.Fatalf("saving too much: %d", code)
	}
	if n, _ := a.Reg.MustClass(specClass).Count(context.Background(), runtime.Query{}); n != 0 {
		t.Fatalf("%d versions before any save", n)
	}

	// A save keeps a version — the text, who, when — and the page shows it.
	edited := strings.Replace(builtSpec, "- A walk has a route\n", "- A walk has a route\n- A walk has a length\n", 1)
	edited = strings.Replace(edited, "Officers approve each walk.", "Officers approve each walk within a week.", 1)
	code, _, loc := save(owner, strings.ReplaceAll(edited, "\n", "\r\n"))
	if code != http.StatusSeeOther || loc != "/admin/specification?saved=1" {
		t.Fatalf("saving: %d %s", code, loc)
	}
	_, body, _ = owner.get(loc)
	if !strings.Contains(body, "Saved as version 1.") || !strings.Contains(body, "<li>A walk has a length") || !strings.Contains(body, "Version 1, saved ") || !strings.Contains(body, "by admin@example.com") {
		t.Fatalf("the page after a save:\n%s", body)
	}
	if strings.Contains(body, "implementation names") {
		t.Fatalf("advice about a text that names nothing of the implementation:\n%s", body)
	}
	recs, err := a.Reg.MustClass(specClass).List(context.Background(), runtime.Query{})
	if err != nil || len(recs) != 1 || keptSpec(t, a, "1") != strings.TrimSpace(edited) || recs[0].Int("number") != 1 || recs[0].Int("parts") != 1 || recs[0].String("saved_by") != "admin@example.com" || recs[0].Int("size") != int64(len(edited)-1) || recs[0].String("created_at") == "" {
		t.Fatalf("the version kept: %v %+v", err, recs)
	}
	// The app's own file is as it was: a save changes the stored document alone.
	if b, _ := os.ReadFile(filepath.Join(dir, "spec", "business-logic.md")); string(b) != builtSpec {
		t.Fatalf("the app's file was changed:\n%s", b)
	}

	// Ahead of the app: the notice, and the changes line by line.
	if !strings.Contains(body, "The specification has been edited since the app was built") || !strings.Contains(body, `href="/admin/specification?view=changes"`) {
		t.Fatalf("no notice that the text is ahead of the app:\n%s", body)
	}
	code, body, _ = owner.get("/admin/specification?view=changes")
	for _, want := range []string{"<ins>+ - A walk has a length</ins>", "<del>- Officers approve each walk.</del>", "<ins>+ Officers approve each walk within a week.</ins>", "<span>  - A walk has a route</span>", "2 lines added, 1 removed", "unchanged line"} {
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Fatalf("the changes lack %q: %d\n%s", want, code, body)
		}
	}
	if strings.Contains(body, "<ins>+ # Walk Club") || strings.Contains(body, "<del>- # Walk Club") {
		t.Fatalf("an unchanged line is shown as changed:\n%s", body)
	}

	// Advice, never a refusal: names of the implementation in the text are listed after the save.
	named := edited + "\nA walk's `Route` and its start_date are kept; `trip.mode` too. Not every under_score is a name.\n"
	if code, _, loc = save(owner, named); code != http.StatusSeeOther {
		t.Fatalf("saving a text with implementation names: %d", code)
	}
	_, body, _ = owner.get(loc)
	if !strings.Contains(body, "Saved as version 2.") || !strings.Contains(body, "these look like implementation names; the specification should describe what the app does, not how") {
		t.Fatalf("no advice after the save:\n%s", body)
	}
	for _, want := range []string{"<li><code>Route</code></li>", "<li><code>start_date</code></li>", "<li><code>trip.mode</code></li>"} {
		if !strings.Contains(body, want) {
			t.Fatalf("the advice lacks %s:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<li><code>under_score</code></li>") {
		t.Fatalf("a word that is no name of the model is listed:\n%s", body)
	}
	if recs, _ := a.Reg.MustClass(specClass).List(context.Background(), runtime.Query{OrderBy: "number desc", Limit: 1}); len(recs) != 1 || keptSpec(t, a, "2") != strings.TrimSpace(named) {
		t.Fatalf("the text was not saved as written: %+v", recs)
	}
	if _, body, _ := owner.get("/admin/specification"); strings.Contains(body, "implementation names") {
		t.Fatalf("the advice outlasts the save's own answer:\n%s", body)
	}

	// History: every version, each to open, and one restored — saved again as the newest.
	code, body, _ = owner.get("/admin/specification?view=history")
	if code != http.StatusOK || !strings.Contains(body, `href="/admin/specification?version=1">Version 1</a>`) || !strings.Contains(body, "Version 2</a> (current)") || strings.Count(body, "admin@example.com</td>") != 2 || !strings.Contains(body, " bytes</td>") || strings.Count(body, `name="action" value="restore"`) != 1 {
		t.Fatalf("the history: %d\n%s", code, body)
	}
	if code, body, _ := owner.get("/admin/specification?version=1"); code != http.StatusOK || !strings.Contains(body, "<h2>Version 1</h2>") || !strings.Contains(body, "<li>A walk has a length") || strings.Contains(body, "start_date") || !strings.Contains(body, `name="version" value="1"`) {
		t.Fatalf("version 1: %d\n%s", code, body)
	}
	if code, _, _ := owner.get("/admin/specification?version=99"); code != http.StatusNotFound {
		t.Fatalf("a version that is not there: %d", code)
	}
	code, _, loc = owner.post("/admin/specification", url.Values{"action": {"restore"}, "version": {"1"}})
	if code != http.StatusSeeOther || loc != "/admin/specification?restored=1" {
		t.Fatalf("restoring version 1: %d %s", code, loc)
	}
	_, body, _ = owner.get(loc)
	if !strings.Contains(body, "Version 1 was restored: it is saved again as version 3.") || strings.Contains(body, "start_date") || !strings.Contains(body, "Version 3, saved ") {
		t.Fatalf("after the restore:\n%s", body)
	}
	recs, _ = a.Reg.MustClass(specClass).List(context.Background(), runtime.Query{OrderBy: "number"})
	if len(recs) != 3 || keptSpec(t, a, "1") != strings.TrimSpace(edited) || keptSpec(t, a, "2") != strings.TrimSpace(named) || keptSpec(t, a, "3") != strings.TrimSpace(edited) || recs[2].Int("number") != 3 || recs[2].Int("restored_from") != 1 {
		t.Fatalf("the versions after a restore (none is changed or removed): %+v", recs)
	}
	if _, body, _ := owner.get("/admin/specification?view=history"); !strings.Contains(body, "Version 3</a> (current)") || !strings.Contains(body, "version 1 restored") {
		t.Fatalf("the history after a restore:\n%s", body)
	}
	if code, _, _ := owner.post("/admin/specification", url.Values{"action": {"restore"}, "version": {"99"}}); code != http.StatusNotFound {
		t.Fatalf("restoring a version that is not there: %d", code)
	}

	// For the builder: the current text with its version and time, read from the app's files and database.
	rep, err := Specification(context.Background(), dir, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Source != "saved" || rep.Text != edited || rep.Version != 3 || rep.SavedBy != "admin@example.com" || rep.RestoredFrom != 1 || !rep.File || !rep.Ahead || len(rep.SavedAt) != 20 || !strings.HasSuffix(rep.SavedAt, "Z") {
		t.Fatalf("the builder's read: %+v", rep)
	}

	// The versions are the app's data: another node of the app — here the app started again — has them.
	srv.Close()
	a.Close()
	_, srv2 := newServicesApp(t, dir, key)
	// Saved back to what the app was built from, the text is no longer ahead.
	owner2 := newBrowser(t, srv2)
	if code, body, h := owner2.get(strings.TrimPrefix(AdminLink(key, "admin@example.com", srv2.URL, 0), srv2.URL)); code != http.StatusSeeOther || h.Get("Location") != "/admin/services" {
		t.Fatalf("the owner's link: %d %s\n%s", code, h.Get("Location"), body)
	}
	if _, body, _ := owner2.get("/admin/specification"); !strings.Contains(body, "Version 3, saved ") || !strings.Contains(body, "has been edited since the app was built") {
		t.Fatalf("the page after a restart:\n%s", body)
	}
	if code, _, _ := save(owner2, builtSpec); code != http.StatusSeeOther {
		t.Fatalf("saving the built text: %d", code)
	}
	if _, body, _ := owner2.get("/admin/specification"); !strings.Contains(body, "Version 4, saved ") || strings.Contains(body, "has been edited since") || strings.Contains(body, "view=changes") {
		t.Fatalf("the page once the text is the file's again:\n%s", body)
	}
	if rep, err := Specification(context.Background(), dir, "", ""); err != nil || rep.Version != 4 || rep.Ahead || rep.Text != builtSpec {
		t.Fatalf("the builder's read once the text is the file's again: %v %+v", err, rep)
	}
}

// An app built without a specification: the page says so and offers to start
// one; the first save is ahead of the app, every line of it added.
func TestSpecificationStarted(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	_, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	code, body, _ := owner.get("/admin/specification")
	if code != http.StatusOK || !strings.Contains(body, "This app has no specification yet.") || !strings.Contains(body, `href="/admin/specification?view=edit">Start the specification</a>`) || strings.Contains(body, "view=implementation") {
		t.Fatalf("the page of an app with no specification: %d\n%s", code, body)
	}
	if code, _, _ := owner.get("/admin/specification?view=implementation"); code != http.StatusNotFound {
		t.Fatalf("the implementation tab of an app without the file: %d", code)
	}
	if rep, err := Specification(context.Background(), dir, "", ""); err != nil || rep.Source != "none" || rep.Text != "" || rep.File || rep.Ahead || rep.Version != 0 {
		t.Fatalf("the builder's read of an app with none: %v %+v", err, rep)
	}
	// What is written is text, whatever it holds.
	text := "# Shop\n\nA visitor <script>alert(1)</script> buys [things](javascript:alert(1)).\n"
	if code, _, _ := owner.post("/admin/specification", url.Values{"action": {"save"}, "text": {text}}); code != http.StatusSeeOther {
		t.Fatalf("the first save: %d", code)
	}
	_, body, _ = owner.get("/admin/specification")
	if !strings.Contains(body, "<h2>Shop</h2>") || strings.Contains(body, "<script>alert(1)") || strings.Contains(body, `href="javascript`) || !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") {
		t.Fatalf("the text drawn:\n%s", body)
	}
	if !strings.Contains(body, "has been edited since the app was built") {
		t.Fatalf("a specification started here is ahead of the app:\n%s", body)
	}
	if _, body, _ := owner.get("/admin/specification?view=changes"); !strings.Contains(body, "<ins>+ # Shop</ins>") || strings.Contains(body, "<del>") || !strings.Contains(body, "the app was built without one") {
		t.Fatalf("the changes of a specification started here:\n%s", body)
	}
	if _, body, _ := owner.get("/admin/specification?view=edit"); !strings.Contains(body, "&lt;script&gt;alert(1)&lt;/script&gt;") || strings.Contains(body, "<script>alert(1)") {
		t.Fatalf("the form's text:\n%s", body)
	}
	if rep, err := Specification(context.Background(), dir, "", ""); err != nil || rep.Source != "saved" || rep.Text != text || rep.File || !rep.Ahead || rep.Version != 1 {
		t.Fatalf("the builder's read: %v %+v", err, rep)
	}
}

// An app with a page of its own where the server's goes keeps it: the
// server's is beside it, and the navigation and the page's forms say where.
func TestSpecificationPathTaken(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	os.WriteFile(filepath.Join(dir, "pages", "ownspec.yaml"), []byte("path: /admin/specification\ntitle: The app's own page\naccess: admin\ninterface_views:\n  - {component: table, name: list, data: {class: Kit}, slots: {columns: [name]}}\n"), 0o644)
	_, srv := newServicesApp(t, dir, []byte("0123456789abcdef0123456789abcdef"))
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")
	if code, body, _ := owner.get("/admin/specification"); code != http.StatusOK || !strings.Contains(body, "<h1>The app&#39;s own page</h1>") {
		t.Fatalf("the app's own page: %d\n%s", code, body)
	}
	code, body, _ := owner.get("/admin/_specification?view=edit")
	if code != http.StatusOK || !strings.Contains(body, `<form method="post" action="/admin/_specification"`) || !strings.Contains(body, `<a href="/admin/_specification" class="active">Specification</a>`) {
		t.Fatalf("the server's page beside it: %d\n%s", code, body)
	}
	if code, _, loc := owner.post("/admin/_specification", url.Values{"action": {"save"}, "text": {"# Ours\n"}}); code != http.StatusSeeOther || loc != "/admin/_specification?saved=1" {
		t.Fatalf("saving there: %d %s", code, loc)
	}
}

func TestSpecDiff(t *testing.T) {
	text := func(d []specDiffLine) string {
		var b strings.Builder
		for _, l := range d {
			b.WriteString(l.Op + l.Text + "\n")
		}
		return b.String()
	}
	d, add, rem := specDiff("a\nb\nc\nd\ne\nf\ng\nh\ni\nj\n", "a\nb\nc\nd\ne\nf\nG\nh\ni\nj\nk\n")
	if got := text(d); got != "@… 3 unchanged lines …\n d\n e\n f\n-g\n+G\n h\n i\n j\n+k\n" || add != 2 || rem != 1 {
		t.Fatalf("%d added, %d removed:\n%s", add, rem, got)
	}
	if d, add, rem := specDiff("", "x\ny\n"); text(d) != "+x\n+y\n" || add != 2 || rem != 0 {
		t.Fatalf("from nothing: %s", text(d))
	}
	if d, add, rem := specDiff("x\ny\n", "x\ny\n"); len(d) != 1 || d[0].Op != "@" || add != 0 || rem != 0 {
		t.Fatalf("the same text: %s", text(d))
	}
	if d, add, rem := specDiff("x\nb\ny\n", "y\nb\nx\n"); add != 2 || rem != 2 || len(d) != 5 {
		t.Fatalf("lines exchanged: %d %d\n%s", add, rem, text(d))
	}
	// two texts too long to compare line against line are still told apart
	long := func(p string) string {
		var b strings.Builder
		for i := 0; i < 3000; i++ {
			b.WriteString(p + strings.Repeat("i", i%7) + "\n")
		}
		return b.String()
	}
	if _, add, rem := specDiff(long("a"), long("b")); add != 3000 || rem != 3000 {
		t.Fatalf("long texts: %d added, %d removed", add, rem)
	}
}

// A long specification is kept in parts, each a text column's worth, and
// read back as it was written to the byte: a part that would start or end
// with a blank line or a space loses nothing to a store that trims a text.
// A version is there only when all of it is.
func TestSpecificationInParts(t *testing.T) {
	if os.Getenv("DDF_TEST_MYSQL_DSN") != "" {
		t.Skip("the routed fixture is SQLite")
	}
	// The parts are cut between characters, after a line's end where one is near.
	for _, text := range []string{"", "x", strings.Repeat("é", 70000), strings.Repeat("a line\n", 20000), strings.Repeat("x", 59998), strings.Repeat("x", 59999), strings.Repeat("€", 19999) + "\n" + strings.Repeat("€", 30000)} {
		parts := specSplit(text)
		if strings.Join(parts, "") != text {
			t.Fatalf("the parts of %d bytes are not the text", len(text))
		}
		for i, p := range parts {
			if len(p)+2 > specPartBytes || !utf8.ValidString(p) || (p == "" && text != "") {
				t.Fatalf("part %d of %d bytes: %d bytes, valid %v", i+1, len(text), len(p), utf8.ValidString(p))
			}
		}
	}
	if parts := specSplit(strings.Repeat("a line\n", 20000)); len(parts) != 3 || !strings.HasSuffix(parts[0], "\n") || !strings.HasSuffix(parts[1], "\n") {
		t.Fatalf("lines are not kept whole: %d parts", len(parts))
	}

	dir := servicesFixture(t, true)
	os.RemoveAll(filepath.Join(dir, "theme"))
	key := []byte("0123456789abcdef0123456789abcdef")
	a, srv := newServicesApp(t, dir, key)
	owner := newBrowser(t, srv)
	owner.signup("admin@example.com", "Owner")

	// 200 KB of one unbroken line each side of blank lines and trailing spaces,
	// placed where the parts are cut: a part begins and ends with them.
	const most = specPartBytes - 2
	var b strings.Builder
	b.WriteString("# Long\n\n")
	for b.Len() < 200000 {
		at := (b.Len()/most + 1) * most // the next cut, were the text cut by size alone
		b.WriteString(strings.Repeat("w", at-b.Len()-7))
		b.WriteString("  \n\n\n \t ") // ... the cut falls among these
		b.WriteString("  indented after a blank line, ending in spaces   \n\n\né")
	}
	b.WriteString("\n\nThe end.  \n\n")
	written := b.String()
	want := normSpec(written)
	chunks := specSplit(want)
	edges := 0
	for _, c := range chunks {
		if strings.TrimSpace(c) != c {
			edges++
		}
	}
	if len(want) < 200000 || len(chunks) < 4 || edges < 3 {
		t.Fatalf("the text does not try the cuts: %d bytes, %d parts, %d that begin or end with space", len(want), len(chunks), edges)
	}
	if code, body, _ := owner.post("/admin/specification", url.Values{"action": {"save"}, "text": {strings.ReplaceAll(written, "\n", "\r\n")}}); code != http.StatusSeeOther {
		t.Fatalf("saving 200 KB: %d %s", code, extractAlert(body))
	}
	if got := keptSpec(t, a, "1"); got != want {
		t.Fatalf("the text read back is not the text saved: %d bytes of %d", len(got), len(want))
	}
	ctx := context.Background()
	heads, _ := a.Reg.MustClass(specClass).List(ctx, runtime.Query{})
	parts, _ := a.Reg.MustClass(specPartClass).List(ctx, runtime.Query{OrderBy: "part"})
	if len(heads) != 1 || heads[0].Int("size") != int64(len(want)) || heads[0].Int("parts") != int64(len(chunks)) || len(parts) != len(chunks) {
		t.Fatalf("the version kept: %d heads, %d parts of %d", len(heads), len(parts), len(chunks))
	}
	for i, p := range parts {
		if p.Int("version") != 1 || p.Int("part") != int64(i+1) || len(p.String("body")) > specPartBytes || p.String("body") != "|"+chunks[i]+"|" {
			t.Fatalf("part %d as kept: version %d, part %d, %d bytes", i+1, p.Int("version"), p.Int("part"), len(p.String("body")))
		}
	}
	// The page shows it, the form holds it whole, and the builder reads the same.
	if _, body, _ := owner.get("/admin/specification"); !strings.Contains(body, "Saved") && !strings.Contains(body, "Version 1, saved ") || !strings.Contains(body, "<p>The end.</p>") {
		t.Fatalf("the page of a long specification")
	}
	if _, body, _ := owner.get("/admin/specification?view=edit"); !strings.Contains(body, html.EscapeString(want)+"</textarea>") {
		t.Fatalf("the form does not hold the whole text")
	}
	if _, body, _ := owner.get("/admin/specification?view=history"); !strings.Contains(body, " KB</td>") {
		t.Fatalf("the history of a long specification:\n%s", body)
	}
	rep, err := Specification(ctx, dir, "", "")
	if err != nil || rep.Source != "saved" || rep.Version != 1 || rep.Text != want+"\n" {
		t.Fatalf("the builder's read of a long specification: %v, %d bytes", err, len(rep.Text))
	}
	// Up to 1 MB is kept; more is refused.
	big := strings.Repeat("A line of the specification.\n", (maxSpecBytes-100)/29)
	if code, body, _ := owner.post("/admin/specification", url.Values{"action": {"save"}, "text": {big}}); code != http.StatusSeeOther {
		t.Fatalf("saving nearly 1 MB: %d %s", code, extractAlert(body))
	}
	if got := keptSpec(t, a, "2"); got != strings.TrimSpace(big) {
		t.Fatalf("nearly 1 MB read back: %d bytes of %d", len(got), len(big)-1)
	}
	if code, body, _ := owner.post("/admin/specification", url.Values{"action": {"save"}, "text": {strings.Repeat("x", maxSpecBytes+1)}}); code != http.StatusOK || !strings.Contains(body, `class="alert"`) {
		t.Fatalf("saving more than 1 MB: %d", code)
	}

	// A version is whole or it is not there. Parts whose head was never written
	// (a save that stopped) are no version, and the next save takes a number past them.
	st, _ := a.specStore(ctx)
	if err := st.parts.Save(ctx, st.parts.New(map[string]any{"version": int64(3), "part": int64(1), "body": "|left behind|"})); err != nil {
		t.Fatal(err)
	}
	if cur, text, err := st.latest(); err != nil || cur.Int("number") != 2 || text != strings.TrimSpace(big) {
		t.Fatalf("the current version beside parts with no head: %v", err)
	}
	if code, _, _ := owner.get("/admin/specification?version=3"); code != http.StatusNotFound {
		t.Fatalf("parts with no head, opened as a version: %d", code)
	}
	if code, _, _ := owner.post("/admin/specification", url.Values{"action": {"save"}, "text": {"# Short again\n"}}); code != http.StatusSeeOther {
		t.Fatalf("a save after one that stopped: %d", code)
	}
	if cur, text, _ := st.latest(); cur == nil || cur.Int("number") != 4 || text != "# Short again" {
		t.Fatalf("the save after one that stopped: %+v %q", cur, text)
	}
	// A head whose parts are not all there is no version either: the one before it is current.
	if err := st.vers.Save(ctx, st.vers.New(map[string]any{"number": int64(5), "size": int64(120000), "parts": int64(3), "saved_by": "x"})); err != nil {
		t.Fatal(err)
	}
	if err := st.parts.Save(ctx, st.parts.New(map[string]any{"version": int64(5), "part": int64(1), "body": "|only the first|"})); err != nil {
		t.Fatal(err)
	}
	if cur, text, _ := st.latest(); cur == nil || cur.Int("number") != 4 || text != "# Short again" {
		t.Fatalf("the current version beside a head without its parts: %+v", cur)
	}
	if rep, err := Specification(ctx, dir, "", ""); err != nil || rep.Version != 4 || rep.Text != "# Short again\n" {
		t.Fatalf("the builder's read beside a head without its parts: %v %+v", err, rep)
	}
	if _, body, _ := owner.get("/admin/specification"); !strings.Contains(body, "Version 4, saved ") || !strings.Contains(body, "<h2>Short again</h2>") {
		t.Fatalf("the page beside a head without its parts")
	}
}
