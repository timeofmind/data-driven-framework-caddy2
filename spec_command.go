package datadriven

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"

	"github.com/timeofmind/data-driven-framework-caddy2/app"
)

// caddy specification reports an app's specification as its Specification
// page has it (app.Specification): for the builder that owns the app's files,
// so what the app's admins wrote is what the app is next built from.
func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "specification",
		Usage: "--app <dir> [--dsn <dsn>] [--driver mysql|sqlite] [--json]",
		Short: "Reports an app's specification as its Specification page has it",
		Long: `Reports the current business-logic specification of the app in <dir>: the
newest version an admin saved on the app's Specification page, with its
version number, when it was saved and by whom; or, where nobody has saved one,
the app's own spec/business-logic.md. It says whether the text differs from
that file — whether the specification was edited since the app was built.

A saved version's text is kept in parts (dd_spec_versions, dd_spec_parts) and is
given here whole, as it was written; a version whose parts are not all there
is passed over for the one before it.

The versions are read from the app's database: --dsn, or the environment
variable the routing names for it. An app with no routing file keeps them in
the one database its server configures: give it with --dsn and --driver, or
the app's file alone is reported. Nothing is opened, sent or changed.

Without --json the text goes to standard output and one line about it to
standard error.`,
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().String("app", "", "the app's directory (its app.yaml)")
			cmd.Flags().String("dsn", "", "the app's database (default: the variable its routing names)")
			cmd.Flags().String("driver", "mysql", "the database's kind, for an app with no routing file: mysql or sqlite")
			cmd.Flags().Bool("json", false, "print JSON")
			cmd.RunE = caddycmd.WrapCommandFuncForCobra(cmdSpecification)
		},
	})
}

func cmdSpecification(fl caddycmd.Flags) (int, error) {
	dir := fl.String("app")
	if dir == "" {
		return caddy.ExitCodeFailedStartup, fmt.Errorf("--app is required")
	}
	rep, err := app.Specification(context.Background(), dir, fl.String("driver"), fl.String("dsn"))
	if err != nil {
		return caddy.ExitCodeFailedStartup, err
	}
	if fl.Bool("json") {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			return caddy.ExitCodeFailedStartup, err
		}
		return caddy.ExitCodeSuccess, nil
	}
	switch rep.Source {
	case "saved":
		state := "as the app was built"
		if rep.Ahead {
			state = "edited since the app was built"
		}
		fmt.Fprintf(os.Stderr, "version %d, saved %s by %s: %s\n", rep.Version, rep.SavedAt, rep.SavedBy, state)
	case "file":
		fmt.Fprintln(os.Stderr, "no saved version: the app's own spec/business-logic.md")
	default:
		fmt.Fprintln(os.Stderr, "no specification")
	}
	fmt.Print(rep.Text)
	return caddy.ExitCodeSuccess, nil
}
