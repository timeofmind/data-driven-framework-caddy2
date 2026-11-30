package app

import (
	"strings"
	"testing"
)

// A committed look is read back as words for <html> and a stylesheet of its
// numbers; what is no word or no number is left out; none committed is none.
func TestLookValues(t *testing.T) {
	a := &App{}
	a.setLookValues(nil)
	if w, sheet := a.lookOverlay(); len(w) != 0 || sheet != "" {
		t.Errorf("nothing committed: %v %q", w, sheet)
	}
	a.setLookValues(map[string]string{
		"words":   `{"system":"tailwind","accent":"emerald","radius":"","Bad Name":"x","nav":"\"><script>"}`,
		"numbers": `{"backdrop_angle":180,"backdrop_overlay":0.6,"bad name":1}`,
	})
	w, sheet := a.lookOverlay()
	if w["accent"] != "emerald" || w["system"] != "tailwind" {
		t.Errorf("words: %v", w)
	}
	if v, ok := w["radius"]; !ok || v != "" {
		t.Errorf("a word taken away is kept as empty: %v", w)
	}
	if _, ok := w["Bad Name"]; ok {
		t.Errorf("a name that is no word: %v", w)
	}
	if _, ok := w["nav"]; ok {
		t.Errorf("a value that is no word: %v", w)
	}
	st := a.lookNow()
	if !strings.Contains(st.css, "--dd-backdrop_angle: 180;") || !strings.Contains(st.css, "--dd-backdrop_overlay: 0.6;") || strings.Contains(st.css, "bad") {
		t.Errorf("css: %s", st.css)
	}
	if !strings.HasPrefix(sheet, lookSheetPath+"?v=") {
		t.Errorf("sheet: %q", sheet)
	}
}
