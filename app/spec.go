package app

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/model"
	"github.com/timeofmind/data-driven-framework-go/routing"
	"github.com/timeofmind/data-driven-framework-go/runtime"
	"github.com/timeofmind/data-driven-framework-go/shop"
	webux "github.com/timeofmind/data-driven-framework-go/web-ux"
)

// Specification: the admin page every app has, where its admins read and
// edit the app's business-logic specification — what the app does, written
// by people, free of how it is built.
//
// The app's directory holds the version the running app was built from:
// spec/business-logic.md, beside model/ and pages/. A sister file,
// spec/implementation.md (how each function is built and why), is shown
// read-only when it is there.
//
// An edit is a person's alone: one form, one textarea. Saving keeps a new
// version — the whole text, who saved it and when — in the app's own data
// (FrameworkSpecVersion), so it holds on every node at once and outlasts a
// restart and a redeploy. It changes that document and nothing else: no
// listener is told, no job runs, the app stays as it is. A version is never
// changed or deleted; restoring one saves it again as the newest.
//
// The current specification is the newest saved version, else the file.
// When it differs from the file it is ahead of the app: the page says so
// and shows what changed, line by line. The app's builder reads the current
// text with Specification (the caddy specification command).

const (
	specPath      = "/admin/specification"
	specPathTaken = "/admin/_specification" // when the app has its own page at specPath
	// The app's own files, under its directory.
	specFile     = "spec/business-logic.md"
	specImplFile = "spec/implementation.md"
	specClass    = "FrameworkSpecVersion"
	// maxSpecBytes is the longest specification kept: what the column that
	// holds it takes in every store (MySQL's TEXT is 64 KB).
	maxSpecBytes = 60000
	// specHistoryShown is how many versions the History view lists.
	specHistoryShown = 100
)

// normSpec is a specification's text as it is kept and compared: its lines
// ended one way, nothing before its first line or after its last (as a
// store keeps a text).
func normSpec(s string) string {
	s = strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
	return strings.TrimSpace(s)
}

// specFileText reads one of the app's specification files: its text, and
// whether the app has it (a file of nothing is none).
func specFileText(dir, name string) (string, bool) {
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		return "", false
	}
	s := normSpec(string(b))
	return s, s != ""
}

// latestSpec is the newest saved version — the one of the highest number —,
// nil when nobody has saved one.
func latestSpec(ctx context.Context, h *runtime.Handle) (*runtime.Record, error) {
	recs, err := h.List(ctx, runtime.Query{OrderBy: "number desc", Limit: 1})
	if err != nil || len(recs) == 0 {
		return nil, err
	}
	return recs[0], nil
}

// specVersion is the saved version of a number.
func specVersion(ctx context.Context, h *runtime.Handle, number string) (*runtime.Record, error) {
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n < 1 {
		return nil, runtime.ErrNotFound
	}
	return h.First(ctx, runtime.Query{Where: []runtime.Cond{runtime.Eq("number", n)}})
}

// keepSpec saves a text as the next version and answers it. Two admins who
// save at one moment are given a number each: the number is unique, and the
// one refused it takes the next.
func (a *App) keepSpec(ctx context.Context, h *runtime.Handle, body, by string, restored int64) (*runtime.Record, error) {
	var err error
	for try := 0; try < 3; try++ {
		var last *runtime.Record
		if last, err = latestSpec(ctx, h); err != nil {
			return nil, err
		}
		vals := map[string]any{"number": int64(1), "body": body, "size": int64(len(body)), "saved_by": by}
		if last != nil {
			vals["number"] = last.Int("number") + 1
		}
		if restored > 0 {
			vals["restored_from"] = restored
		}
		rec := h.New(vals)
		if err = h.Save(ctx, rec); err == nil {
			a.log.Info("specification saved", "version", vals["number"], "by", by, "bytes", len(body), "restored_from", restored)
			return rec, nil
		}
	}
	return nil, err
}

type specPage struct {
	View           string // read | edit | changes | history | version | implementation
	Message, Error string
	HasDoc         bool // there is a specification: a saved version or the file
	HasFile        bool // the app was built with one
	Ahead          bool // the current text is not the file's
	HTML           template.HTML
	Text           string
	MaxChars       string
	// The current version, when it is a saved one.
	Version           int64
	SavedBy, SavedAt  string
	HasImplementation bool
	Diff              []specDiffLine
	Added, Removed    int
	Versions          []specVersionRow
	More              bool
	Shown             specVersionRow
	Advisory          []string
}

type specVersionRow struct {
	ID           int64 // the version's number
	At, By, Size string
	Current      bool
	RestoredFrom int64
}

func specRow(r *runtime.Record, current int64) specVersionRow {
	return specVersionRow{ID: r.Int("number"), At: specTime(r.String("created_at")), By: r.String("saved_by"), Size: specSize(r.Int("size")),
		Current: r.Int("number") == current, RestoredFrom: r.Int("restored_from")}
}

func specTime(at string) string {
	return strings.Replace(at[:min(len(at), 16)], "T", " ", 1) + " UTC"
}

func specSize(n int64) string {
	if n < 1000 {
		return fmt.Sprintf("%d bytes", n)
	}
	return fmt.Sprintf("%.1f KB", float64(n)/1000)
}

// specAdmin serves the Specification page and its saves.
func (a *App) specAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.specPath); !ok {
		return err
	}
	ctx := rq.ctx()
	h, err := a.Reg.Class(specClass)
	if err != nil {
		return err
	}
	file, hasFile := specFileText(a.cfg.AppDir, specFile)
	cur, err := latestSpec(ctx, h)
	if err != nil {
		return err
	}
	text := file
	if cur != nil {
		text = normSpec(cur.String("body"))
	}
	pg := specPage{View: "read", HasFile: hasFile, HasDoc: text != "", Ahead: cur != nil && text != file, Text: text,
		MaxChars: "60,000"}
	_, pg.HasImplementation = specFileText(a.cfg.AppDir, specImplFile)
	if cur != nil {
		pg.Version, pg.SavedBy, pg.SavedAt = cur.Int("number"), cur.String("saved_by"), specTime(cur.String("created_at"))
	}
	q := rq.r.URL.Query()
	here := a.url(a.specPath)

	if rq.r.Method == http.MethodPost {
		f := rq.r.PostForm
		keep := func(body string, from int64) error {
			_, err := a.keepSpec(ctx, h, body, a.specActor(rq), from)
			return err
		}
		switch f.Get("action") {
		case "save":
			body := normSpec(f.Get("text"))
			switch {
			case body == "":
				pg.Error = "The specification is empty, so nothing was saved. Write what the app does, then save."
			case len(body) > maxSpecBytes:
				pg.Error = fmt.Sprintf("The specification is too long to keep: %d bytes, and the most is %d. Nothing was saved. Shorten it, then save.", len(body), maxSpecBytes)
			case body == text:
				http.Redirect(rq.w, rq.r, here+"?saved=same", http.StatusSeeOther)
				return nil
			default:
				if err := keep(body, 0); err != nil {
					return err
				}
				http.Redirect(rq.w, rq.r, here+"?saved=1", http.StatusSeeOther)
				return nil
			}
			pg.View, pg.Text = "edit", strings.ReplaceAll(f.Get("text"), "\r\n", "\n") // what they wrote, to mend
			a.site.Render(a.webRequest(rq), "specification", "Specification", pg)
			return nil
		case "restore":
			old, err := specVersion(ctx, h, f.Get("version"))
			if errors.Is(err, runtime.ErrNotFound) {
				return errStatus(http.StatusNotFound, "There is no such version of the specification.")
			}
			if err != nil {
				return err
			}
			id := old.Int("number")
			if normSpec(old.String("body")) == text {
				http.Redirect(rq.w, rq.r, here+"?saved=same", http.StatusSeeOther)
				return nil
			}
			if err := keep(old.String("body"), id); err != nil {
				return err
			}
			http.Redirect(rq.w, rq.r, here+"?restored="+strconv.FormatInt(id, 10), http.StatusSeeOther)
			return nil
		}
		return errStatus(http.StatusBadRequest, "Unknown action")
	}

	switch view := q.Get("view"); {
	case q.Get("version") != "":
		old, err := specVersion(ctx, h, q.Get("version"))
		if errors.Is(err, runtime.ErrNotFound) {
			return errStatus(http.StatusNotFound, "There is no such version of the specification.")
		}
		if err != nil {
			return err
		}
		pg.View, pg.Shown, pg.HTML = "version", specRow(old, pg.Version), webux.Markdown(old.String("body"))
	case view == "edit":
		pg.View = "edit"
	case view == "changes":
		pg.View = "changes"
		if pg.Ahead {
			pg.Diff, pg.Added, pg.Removed = specDiff(file, text)
		}
	case view == "history":
		pg.View = "history"
		// the list has no use for the versions' text
		lctx := runtime.Omitting(ctx, map[string]map[string]bool{specClass: {"body": true}})
		recs, err := h.List(lctx, runtime.Query{OrderBy: "number desc", Limit: specHistoryShown + 1})
		if err != nil {
			return err
		}
		if len(recs) > specHistoryShown {
			recs, pg.More = recs[:specHistoryShown], true
		}
		for _, r := range recs {
			pg.Versions = append(pg.Versions, specRow(r, pg.Version))
		}
	case view == "implementation":
		impl, ok := specFileText(a.cfg.AppDir, specImplFile)
		if !ok {
			return errStatus(http.StatusNotFound, "This app has no implementation notes.")
		}
		pg.View, pg.HTML = "implementation", webux.Markdown(impl)
	default:
		pg.HTML = webux.Markdown(text)
		switch saved, restored := q.Get("saved"), q.Get("restored"); {
		case saved == "same":
			pg.Message = "Nothing was changed, so no new version was saved."
		case saved != "" && cur != nil:
			pg.Message = fmt.Sprintf("Saved as version %d. The app itself is unchanged.", cur.Int("number"))
			pg.Advisory = specNames(text, a.Reg.Model)
		case restored != "" && cur != nil && cur.Int("restored_from") > 0:
			pg.Message = fmt.Sprintf("Version %d was restored: it is saved again as version %d. The app itself is unchanged.", cur.Int("restored_from"), cur.Int("number"))
			pg.Advisory = specNames(text, a.Reg.Model)
		}
	}
	a.site.Render(a.webRequest(rq), "specification", "Specification", pg)
	return nil
}

// specActor is the login of the admin signed in: who a version is saved by.
func (a *App) specActor(rq *request) string {
	if a.auth != nil {
		if me, err := a.auth.Load(rq.ctx(), rq.p.ID); err == nil {
			if login := me.String(a.auth.Class.Auth.Login); login != "" {
				return login
			}
		}
	}
	return rq.p.Name
}

var (
	specTickRE  = regexp.MustCompile("`([^`\n]+)`")
	specIdentRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)*$`)
	specWordRE  = regexp.MustCompile(`[A-Za-z_][A-Za-z0-9_]*`)
)

// specNames is what in a specification's text reads like a name of the
// implementation: an identifier in backticks, and a word that is exactly
// one of the model's class or slot names with an underscore in it. In the
// order they are met, each once. It is advice for whoever saved the text;
// nothing is refused or changed for it.
func specNames(text string, m *model.Model) []string {
	const most = 40
	names := map[string]bool{}
	if m != nil {
		for _, c := range m.ConcreteClasses() {
			if frameworkClass(c.Name) {
				continue
			}
			if strings.Contains(c.Name, "_") {
				names[c.Name] = true
			}
			for _, s := range c.AllSlots() {
				if strings.Contains(s.Name, "_") {
					names[s.Name] = true
				}
			}
		}
	}
	var out []string
	seen := map[string]bool{}
	add := func(n string) {
		if !seen[n] && len(out) < most {
			seen[n] = true
			out = append(out, n)
		}
	}
	for _, line := range strings.Split(text, "\n") {
		if t := strings.TrimSpace(line); strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~") {
			continue
		}
		// by where each is met in the line
		type hit struct {
			at   int
			name string
		}
		var hits []hit
		for _, m := range specTickRE.FindAllStringSubmatchIndex(line, -1) {
			if n := strings.TrimSpace(line[m[2]:m[3]]); specIdentRE.MatchString(n) {
				hits = append(hits, hit{m[0], n})
			}
		}
		for _, m := range specWordRE.FindAllStringIndex(line, -1) {
			if n := line[m[0]:m[1]]; names[n] {
				hits = append(hits, hit{m[0], n})
			}
		}
		for len(hits) > 0 {
			first := 0
			for i := range hits {
				if hits[i].at < hits[first].at {
					first = i
				}
			}
			add(hits[first].name)
			hits = append(hits[:first], hits[first+1:]...)
		}
	}
	return out
}

// specDiffLine is one line of the Changes view: Op is "+" (added), "-"
// (removed), " " (in both) or "@" (lines in both left out, Text saying how
// many).
type specDiffLine struct{ Op, Text string }

const (
	// specDiffContext is how many unchanged lines are shown each side of a change.
	specDiffContext = 3
	// specDiffCells bounds the table the lines are compared in; two texts
	// past it are shown as one removed and the other added.
	specDiffCells = 4 << 20
)

// specDiff compares two texts line by line: what turns from into to, with
// the unchanged lines far from any change left out, and how many lines were
// added and removed.
func specDiff(from, to string) (out []specDiffLine, added, removed int) {
	a, b := specLines(from), specLines(to)
	var all []specDiffLine
	// what both start and end with needs no comparing
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	post := 0
	for post < len(a)-pre && post < len(b)-pre && a[len(a)-1-post] == b[len(b)-1-post] {
		post++
	}
	for _, l := range a[:pre] {
		all = append(all, specDiffLine{" ", l})
	}
	ma, mb := a[pre:len(a)-post], b[pre:len(b)-post]
	if n, m := len(ma), len(mb); n*m > specDiffCells {
		for _, l := range ma {
			all = append(all, specDiffLine{"-", l})
		}
		for _, l := range mb {
			all = append(all, specDiffLine{"+", l})
		}
	} else {
		// lcs[i][j]: the longest run of lines ma[i:] and mb[j:] share, in order
		w := m + 1
		lcs := make([]int32, (n+1)*w)
		for i := n - 1; i >= 0; i-- {
			for j := m - 1; j >= 0; j-- {
				switch {
				case ma[i] == mb[j]:
					lcs[i*w+j] = lcs[(i+1)*w+j+1] + 1
				case lcs[(i+1)*w+j] >= lcs[i*w+j+1]:
					lcs[i*w+j] = lcs[(i+1)*w+j]
				default:
					lcs[i*w+j] = lcs[i*w+j+1]
				}
			}
		}
		i, j := 0, 0
		for i < n || j < m {
			switch {
			case i < n && j < m && ma[i] == mb[j]:
				all = append(all, specDiffLine{" ", ma[i]})
				i, j = i+1, j+1
			case i < n && (j == m || lcs[(i+1)*w+j] >= lcs[i*w+j+1]):
				all = append(all, specDiffLine{"-", ma[i]})
				i++
			default:
				all = append(all, specDiffLine{"+", mb[j]})
				j++
			}
		}
	}
	for _, l := range a[len(a)-post:] {
		all = append(all, specDiffLine{" ", l})
	}
	// keep the changes and the lines about them
	near := make([]bool, len(all))
	for i, l := range all {
		switch l.Op {
		case "+":
			added++
		case "-":
			removed++
		default:
			continue
		}
		for k := max(0, i-specDiffContext); k <= min(len(all)-1, i+specDiffContext); k++ {
			near[k] = true
		}
	}
	for i := 0; i < len(all); {
		if near[i] {
			out = append(out, all[i])
			i++
			continue
		}
		k := i
		for k < len(all) && !near[k] {
			k++
		}
		if n := k - i; n == 1 {
			out = append(out, specDiffLine{"@", "… 1 unchanged line …"})
		} else {
			out = append(out, specDiffLine{"@", fmt.Sprintf("… %d unchanged lines …", n)})
		}
		i = k
	}
	return out, added, removed
}

func specLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

// SpecReport is an app's specification as it stands: for the app's builder,
// which owns the app's files and brings the app up to what its admins wrote.
// It is read from the app's files and the versions kept in its database;
// nothing is opened or sent, and reading it changes nothing.
type SpecReport struct {
	// Source is where Text is from: "saved" (the newest version an admin
	// saved on the Specification page), "file" (nobody has saved one: the
	// app's own spec/business-logic.md) or "none" (the app has neither).
	Source string `json:"source"`
	// Text is the current specification, Markdown, its last line ended.
	Text string `json:"text"`
	// Version, SavedAt (UTC) and SavedBy are the saved version's: its number
	// (they only go up), when it was saved and the admin's login.
	Version int64  `json:"version,omitempty"`
	SavedAt string `json:"saved_at,omitempty"`
	SavedBy string `json:"saved_by,omitempty"`
	// RestoredFrom is the earlier version this one saved again, if it did.
	RestoredFrom int64 `json:"restored_from,omitempty"`
	// File: the app's directory has spec/business-logic.md, the version the
	// app was built from.
	File bool `json:"file"`
	// Ahead: Text is not what that file says — the specification was edited
	// since the app was built.
	Ahead bool `json:"ahead"`
}

// Specification reports the current specification of the app in dir. dsn is
// the app's database, where the page keeps the versions admins save; ""
// takes it from the environment variable the routing names for it. driver
// is the database's kind (mysql, sqlite) for an app with no routing file,
// whose one database is the server's to configure; such an app given no dsn
// is reported from its file alone.
func Specification(ctx context.Context, dir, driver, dsn string) (*SpecReport, error) {
	man, err := LoadManifest(dir)
	if err != nil {
		return nil, err
	}
	files, err := man.ModelFiles()
	if err != nil {
		return nil, err
	}
	used, err := man.Uses.Model()
	if err != nil {
		return nil, fmt.Errorf("app.yaml: %w", err)
	}
	m, err := shop.Load(append(used, frameworkSources(files)...)...)
	if err != nil {
		return nil, err
	}
	file, hasFile := specFileText(dir, specFile)
	out := &SpecReport{Source: "none", File: hasFile}
	if hasFile {
		out.Source, out.Text = "file", file+"\n"
	}
	if rfiles := man.RoutingFiles(); len(rfiles) > 0 {
		rt, err := routing.LoadUnresolved(rfiles...)
		if err != nil {
			return nil, err
		}
		route, ok := rt.RouteFor(m.Class(specClass).RouteName())
		if !ok {
			return out, nil
		}
		store := rt.Listeners[route.Source]
		driver = store.Type
		if dsn == "" {
			dsn = store.Settings["dsn"]
			if env, ok := strings.CutPrefix(dsn, "$"); ok {
				if dsn = os.Getenv(env); dsn == "" {
					return nil, fmt.Errorf("the app's database is in %s, which is not set: set it, or give the database", env)
				}
			}
		}
	} else if dsn == "" {
		return out, nil
	}
	reg, err := runtime.Open(m, driver, dsn)
	if err != nil {
		return nil, err
	}
	defer reg.Close()
	h, err := reg.Class(specClass)
	if err != nil {
		return nil, err
	}
	recs, err := h.ListSource(ctx, runtime.Query{OrderBy: "number desc", Limit: 1})
	if err != nil {
		if missingTable(err) {
			return out, nil // a database no node with the page has prepared yet holds none
		}
		return nil, err
	}
	if len(recs) == 0 {
		return out, nil
	}
	r := recs[0]
	at := r.String("created_at")
	body := normSpec(r.String("body"))
	out.Source, out.Text = "saved", body+"\n"
	out.Version, out.SavedBy, out.RestoredFrom = r.Int("number"), r.String("saved_by"), r.Int("restored_from")
	out.SavedAt = strings.Replace(at[:min(len(at), 19)], " ", "T", 1) + "Z"
	out.Ahead = body != file
	return out, nil
}
