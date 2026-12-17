package app

import (
	"context"
	"strings"

	"github.com/timeofmind/data-driven-framework-go/host"
)

// ServiceReport is one of an app's services as its Service Configuration page
// has it: the framework host's report (host.Services), for the app builder.
type ServiceReport = host.ServiceReport

// Services reports the services of the app in dir, with the settings stored
// in its database (dsn, or the one its routing names).
func Services(ctx context.Context, dir, dsn string) ([]ServiceReport, error) {
	return host.Services(ctx, dir, dsn)
}

// missingTable reports an error that says a table is not there yet (a
// database no node has prepared).
func missingTable(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "doesn't exist") || strings.Contains(msg, "no such table") || strings.Contains(msg, "error 1146")
}
