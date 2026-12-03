package datadriven

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"

	"github.com/timeofmind/data-driven-framework-caddy2/app"
)

// caddy services reports an app's services as its Service Configuration page
// has them (app.Services): for the builder that writes the app's routing, so a
// service an admin set up first is the one the routing names.
func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "services",
		Usage: "--app <dir> [--dsn <dsn>] [--json]",
		Short: "Reports an app's services as its Service Configuration page has them",
		Long: `Reports each service of the app in <dir>: its kind, whether the routing
names it or an owner activated it on the Service Configuration page and it
waits to be hooked up, the classes that flow to it, the settings an admin gave
(a secret's value never shown), the settings the routing file gives, and the
required settings neither gives. The settings are read from the app's
database: --dsn, or the environment variable the routing names for it.
Nothing is opened or sent.`,
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().String("app", "", "the app's directory (its app.yaml)")
			cmd.Flags().String("dsn", "", "the app's database (default: the variable its routing names)")
			cmd.Flags().Bool("json", false, "print JSON")
			cmd.RunE = caddycmd.WrapCommandFuncForCobra(cmdServices)
		},
	})
}

func cmdServices(fl caddycmd.Flags) (int, error) {
	dir := fl.String("app")
	if dir == "" {
		return caddy.ExitCodeFailedStartup, fmt.Errorf("--app is required")
	}
	svcs, err := app.Services(context.Background(), dir, fl.String("dsn"))
	if err != nil {
		return caddy.ExitCodeFailedStartup, err
	}
	if fl.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(svcs); err != nil {
			return caddy.ExitCodeFailedStartup, err
		}
		return caddy.ExitCodeSuccess, nil
	}
	if len(svcs) == 0 {
		fmt.Println("no services")
	}
	for _, s := range svcs {
		state := "in the routing"
		if s.Waiting {
			state = "activated, waiting to be hooked up"
		}
		fmt.Printf("%s (%s): %s\n", s.Name, s.Kind, state)
		if len(s.Classes) > 0 {
			fmt.Printf("  flows from: %s\n", strings.Join(s.Classes, ", "))
		}
		for _, g := range s.Given {
			if v, ok := s.Values[g]; ok {
				fmt.Printf("  given: %s = %s\n", g, v)
			} else {
				fmt.Printf("  given: %s (secret)\n", g)
			}
		}
		if len(s.Routing) > 0 {
			fmt.Printf("  in the routing: %s\n", strings.Join(s.Routing, ", "))
		}
		if len(s.Missing) > 0 {
			fmt.Printf("  missing: %s\n", strings.Join(s.Missing, ", "))
		} else {
			fmt.Println("  ready")
		}
	}
	return caddy.ExitCodeSuccess, nil
}
