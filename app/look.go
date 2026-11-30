package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Look & Feel: the admin page where an app's owner changes how the site looks
// (the framework's look.html and look.js): a slider of looks, every style
// setting by hand under it, and Commit. A committed look is kept as the
// services' settings are, under _look, and laid over the look the app was
// built with (theme/style.json) on every page the site draws from then on —
// its words as <html>'s attributes, its numbers in a small stylesheet of its
// own. Nothing of the app's files changes, so the look the app was built with
// is always there to go back to.

const (
	lookPath      = "/admin/look"
	lookPathTaken = "/admin/_look" // when the app has its own page at lookPath
	// lookSheetPath is where the committed look's numbers are served.
	lookSheetPath = "/_dd/look.css"
	// lookSettings is the name the committed look is stored under: words and
	// numbers, each a JSON object.
	lookSettings = "_look"
	lookMaxWords = 120
)

var lookWord = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

// lookState is the committed look as the pages read it.
type lookState struct {
	words map[string]string
	css   string // the stylesheet of its numbers ("" for none)
	sheet string // its address, with a version
}

func (a *App) lookNow() *lookState {
	a.lookMu.Lock()
	defer a.lookMu.Unlock()
	return a.look
}

// setLookValues reads the stored look (the settings' words and numbers).
func (a *App) setLookValues(v map[string]string) {
	st := &lookState{}
	if w := v["words"]; w != "" {
		words := map[string]string{}
		if json.Unmarshal([]byte(w), &words) == nil {
			st.words = map[string]string{}
			for k, val := range words {
				if lookWord.MatchString(k) && (val == "" || lookWord.MatchString(val)) {
					st.words[k] = val
				}
			}
		}
	}
	if n := v["numbers"]; n != "" {
		numbers := map[string]float64{}
		if json.Unmarshal([]byte(n), &numbers) == nil && len(numbers) > 0 {
			names := make([]string, 0, len(numbers))
			for k := range numbers {
				if lookWord.MatchString(k) && !math.IsNaN(numbers[k]) && !math.IsInf(numbers[k], 0) {
					names = append(names, k)
				}
			}
			sort.Strings(names)
			var b strings.Builder
			for _, k := range names {
				fmt.Fprintf(&b, " --dd-%s: %s;", k, strconv.FormatFloat(numbers[k], 'f', -1, 64))
			}
			if b.Len() > 0 {
				st.css = "/* the look committed in the admin (Look & Feel): its numbers */\n:root {" + b.String() + " }\n"
				sum := sha256.Sum256([]byte(st.css))
				st.sheet = a.url(lookSheetPath) + "?v=" + hex.EncodeToString(sum[:6])
			}
		}
	}
	a.lookMu.Lock()
	a.look = st
	a.lookMu.Unlock()
}

// lookOverlay is the framework's Options.Look.
func (a *App) lookOverlay() (map[string]string, string) {
	st := a.lookNow()
	if st == nil {
		return nil, ""
	}
	return st.words, st.sheet
}

// lookSheet serves the committed look's numbers.
func (a *App) lookSheet(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Content-Type", "text/css; charset=utf-8")
	h.Set("X-Content-Type-Options", "nosniff")
	if r.URL.Query().Get("v") != "" {
		h.Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		h.Set("Cache-Control", "no-cache")
	}
	css := ""
	if st := a.lookNow(); st != nil {
		css = st.css
	}
	w.Write([]byte(css))
}

type lookPage struct {
	Message, Error string
	Action         string
	Saved          bool
	SavedBy        string
}

func (a *App) lookAdmin(rq *request) error {
	if ok, err := a.adminSection(rq, a.lookPath); !ok {
		return err
	}
	pg := &lookPage{Action: a.url(a.lookPath)}
	if rq.r.Method == http.MethodPost {
		rq.r.ParseForm()
		msg, err := a.saveLook(rq)
		var he *httpError
		switch {
		case errors.As(err, &he):
			return err
		case err != nil:
			pg.Error = err.Error()
		default:
			http.Redirect(rq.w, rq.r, a.url(a.lookPath)+"?done="+url.QueryEscape(msg), http.StatusSeeOther)
			return nil
		}
	} else {
		pg.Message = rq.r.URL.Query().Get("done")
		// what another node saved — but not on the way back from this node's own
		// save, which a database that has not caught up yet would undo here
		if pg.Message == "" {
			a.syncSettings(rq.ctx())
		}
	}
	if st := a.lookNow(); st != nil && (len(st.words) > 0 || st.css != "") {
		pg.Saved = true
	}
	a.site.Render(a.webRequest(rq), "look", "Look & Feel", pg)
	return nil
}

// saveLook commits the look the page sent, or clears the committed one.
func (a *App) saveLook(rq *request) (string, error) {
	f := rq.r.PostForm
	ctx := rq.ctx()
	if f.Get("op") == "clear" {
		for _, k := range []string{"words", "numbers"} {
			if err := a.forgetSetting(ctx, lookSettings, k); err != nil {
				return "", err
			}
		}
		a.setLookValues(nil)
		return "The site is back to the look it was built with.", nil
	}
	var in struct {
		Words   map[string]string  `json:"words"`
		Numbers map[string]float64 `json:"numbers"`
	}
	if err := json.Unmarshal([]byte(f.Get("look")), &in); err != nil {
		return "", errStatus(http.StatusBadRequest, "The look was not sent in a form this page understands")
	}
	if len(in.Words) == 0 || len(in.Words) > lookMaxWords || len(in.Numbers) > lookMaxWords {
		return "", errStatus(http.StatusBadRequest, "That is not a look")
	}
	for k, v := range in.Words {
		if !lookWord.MatchString(k) || (v != "" && !lookWord.MatchString(v)) {
			return "", errStatus(http.StatusBadRequest, "That is not a look: "+k)
		}
	}
	for k, v := range in.Numbers {
		if !lookWord.MatchString(k) || math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 100000 {
			return "", errStatus(http.StatusBadRequest, "That is not a look: "+k)
		}
	}
	words, _ := json.Marshal(in.Words)
	next := map[string]string{"words": string(words)}
	if len(in.Numbers) > 0 {
		numbers, _ := json.Marshal(in.Numbers)
		next["numbers"] = string(numbers)
	}
	if err := a.storeSetting(ctx, rq.p.ID, lookSettings, "words", next["words"], false); err != nil {
		return "", err
	}
	if next["numbers"] == "" {
		if err := a.forgetSetting(ctx, lookSettings, "numbers"); err != nil {
			return "", err
		}
	} else if err := a.storeSetting(ctx, rq.p.ID, lookSettings, "numbers", next["numbers"], false); err != nil {
		return "", err
	}
	a.setLookValues(next)
	return "Committed: the whole site now wears this look.", nil
}
