package app

import (
	"bufio"
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A move on a live: push calendar reaches the other screens on it as a
// placement — where the entry is now — so their library moves the element
// and fetches nothing; a change the entry shows (its title) has none, and the
// view is drawn again.
func TestLivePlacement(t *testing.T) {
	_, srv := newTestApp(t)
	ann := newBrowser(t, srv)
	ann.signup("ann@example.com", "Ann")
	walk := mustID(ann.create("/c/walks/new", url.Values{"day": {"2027-03-10"}, "title": {"Hill loop"}}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/c/walks/calendar?month=2027-03&_live=1", nil)
	resp, err := ann.c.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("the stream: %v %v", err, resp)
	}
	events := make(chan string, 16)
	go func() {
		defer resp.Body.Close()
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok && d != "{}" {
				events <- d
			}
		}
	}()
	next := func(what string) string {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: no event", what)
		}
		return ""
	}
	time.Sleep(100 * time.Millisecond) // the stream is watching
	_, page, _ := ann.get("/c/walks/calendar?month=2027-03")
	view := regexp.MustCompile(`data-dd-view="([^"]+)"`).FindStringSubmatch(page)
	if view == nil {
		t.Fatalf("no calendar:\n%s", page)
	}
	tok := ann.csrf("/c/walks/new")
	code, body, _ := ann.post("/c/walks/calendar", url.Values{"_csrf": {tok}, "_view": {view[1]}, "_op": {"reschedule"}, "_show": {"0"},
		"_record": {itoa(walk)}, "cell": {"2027-03-12"}, "date": {"2027-03-12"}, "_json": {"1"}})
	if code != 200 {
		t.Fatalf("the move: %d %s", code, body)
	}
	if ev := next("the move"); !strings.Contains(ev, `"placements":[{"class":"Walk","record":`+itoa(walk)) || !strings.Contains(ev, `"cell":"2027-03-12"`) {
		t.Errorf("the move's event has no placement: %s", ev)
	}
	ann.post("/c/walks/"+itoa(walk)+"/edit", url.Values{"day": {"2027-03-12"}, "title": {"Hill loop, long"}})
	if ev := next("the new title"); strings.Contains(ev, "placements") {
		t.Errorf("a change the entry shows was placed: %s", ev)
	}
}
