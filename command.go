package datadriven

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/caddyserver/caddy/v2"
	caddycmd "github.com/caddyserver/caddy/v2/cmd"
	"github.com/spf13/cobra"

	"github.com/timeofmind/data-driven-framework-go/host"
)

// caddy admin-link asks an app for a link that signs one of its admins in
// to its admin area, for the builder that made the app and for an operator.
func init() {
	caddycmd.RegisterCommand(caddycmd.Command{
		Name:  "admin-link",
		Usage: "--token-key <file> --login <email> --base-url <url> [--connect <url>]",
		Short: "Asks an app for a link that signs an admin in to its admin area",
		Long: `Asks the app at <base-url> (its public address, base path included) for an
admin's sign-in link that enters — the admin package's DdAdminLink, made
through the records' API as the operator, by the app's token key (the file
the datadriven handler's token_key_file names) — and prints its address,
<base-url>/admin/enter/<key>. Opening it signs the login's account in; a
login with no account yet sets a password there first. It is good for ten
minutes. --connect is where to reach the app when <base-url>'s host does not
lead to it (a node's own address). --ttl is taken and not used.`,
		CobraFunc: func(cmd *cobra.Command) {
			cmd.Flags().String("token-key", "", "the token key file (token_key_file)")
			cmd.Flags().String("login", "", "the admin login to sign in (one of the app's admins)")
			cmd.Flags().String("base-url", "", "the app's public URL")
			cmd.Flags().String("connect", "", "where to reach the app, when not at the base URL's host")
			cmd.Flags().Duration("ttl", 10*time.Minute, "not used: a link that enters is good for ten minutes")
			cmd.RunE = caddycmd.WrapCommandFuncForCobra(cmdAdminLink)
		},
	})
}

func cmdAdminLink(fl caddycmd.Flags) (int, error) {
	keyFile, login, base := fl.String("token-key"), fl.String("login"), fl.String("base-url")
	if keyFile == "" || login == "" || base == "" {
		return caddy.ExitCodeFailedStartup, fmt.Errorf("--token-key, --login and --base-url are required")
	}
	b, err := os.ReadFile(keyFile)
	if err != nil {
		return caddy.ExitCodeFailedStartup, fmt.Errorf("token key: %w", err)
	}
	key := []byte(strings.TrimSpace(string(b)))
	if len(key) == 0 {
		return caddy.ExitCodeFailedStartup, fmt.Errorf("token key: %s is empty", keyFile)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	link, err := host.EnterLink(ctx, base, fl.String("connect"), key, login)
	if err != nil {
		return caddy.ExitCodeFailedStartup, err
	}
	fmt.Println(link)
	return caddy.ExitCodeSuccess, nil
}
