package app

import (
	"testing"

	"github.com/timeofmind/data-driven-framework-go/layer/internal/listener"
	"github.com/timeofmind/data-driven-framework-go/routing"
)

// An admin's sign-in link is mailed through whichever listener of the
// routing sends mail: an SMTP server, or a mail service's API.
func TestAdminLinkGoesByAMailService(t *testing.T) {
	for _, typ := range []string{"smtp", "mail", "mailservice"} {
		rt := &routing.Routing{Listeners: map[string]listener.Config{
			"db":     {Name: "db", Type: "sqlite"},
			"news":   {Name: "news", Type: "maillist"},
			"outbox": {Name: "outbox", Type: typ},
		}}
		if err := adminLinkRoute(rt, "Hasty Dish"); err != nil {
			t.Fatal(err)
		}
		r, ok := rt.Routes[adminLinkClass]
		if !ok || len(r.FlowsTo) != 1 || r.FlowsTo[0].Listener != "outbox" || r.FlowsTo[0].Give["to"] == nil {
			t.Errorf("%s: route %+v", typ, r)
		}
	}
	// a mailing list is not a way to send a letter
	rt := &routing.Routing{Listeners: map[string]listener.Config{"news": {Name: "news", Type: "maillist"}}}
	if adminLinkRoute(rt, "x"); len(rt.Routes) != 0 {
		t.Errorf("routes: %+v", rt.Routes)
	}
}
