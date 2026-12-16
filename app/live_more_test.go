package app

import (
	"net/url"
	"strings"
	"testing"
)

// A thread (component: thread) is drawn by the browser from its data: each row
// with its id, its flags (the status slot's enum, for the stylesheet) and its
// values, each column with the slot it fills; the server sends a plain list.
func TestThreadPresentation(t *testing.T) {
	_, srv := newTestApp(t)
	ann := newBrowser(t, srv)
	ann.signup("ann@example.com", "Ann")
	loc := ann.create("/c/routes/new", url.Values{"name": {"Hill"}, "distance_km": {"5"}})
	id := loc[strings.LastIndex(loc, "/")+1:]
	code, body, _ := ann.get("/c/routes/thread")
	if code != 200 {
		t.Fatalf("thread page: %d", code)
	}
	for _, want := range []string{
		`<section class="view list" data-view="thread" data-dd-push>`,
		`data-dd-c="thread"`,
		`"slot":"text"`, `"slot":"reply"`, `"slot":"status"`,
		`{"id":` + id + `,`,
		`"flags":{"visibility":"private"}`,
		`<ul class="list-plain"><li>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("thread page lacks %q\n%s", want, body)
		}
	}
	if strings.Contains(body, "<table") {
		t.Error("a thread is not a table")
	}
}
