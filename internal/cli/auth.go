package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/spotify"
)

func (a *app) authCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "Log in to Spotify, check or remove the saved login"}
	cmd.AddCommand(a.authLoginCmd(), a.authStatusCmd(), a.authLogoutCmd())
	return cmd
}

// logoutDoc is urn:spindle:auth.logout:2 data.
type logoutDoc struct {
	Removed   bool   `json:"removed"`
	TokenFile string `json:"token_file"`
}

func (a *app) authLoginCmd() *cobra.Command {
	var port int
	var noBrowser bool
	cmd := &cobra.Command{
		Use:   "login",
		Short: "Log in through the browser (PKCE) and save the token",
		Long: `Opens Spotify's consent page and waits for the redirect to
http://127.0.0.1:<port>/callback, which must be registered as a redirect URI
in your Spotify app. The token is saved to token.json (mode 0600) and
refreshed automatically. The output is the same as spindle auth status.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := a.config()
			if err != nil {
				return err
			}
			if cfg.ClientID == "" {
				return spotify.ErrNoClientID
			}
			if port == 0 {
				port = cfg.Port()
			}
			open := a.openBrowser
			if noBrowser {
				open = nil
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Minute)
			defer cancel()
			tok, err := a.auth(cfg).Login(ctx, port, open, a.stderr)
			var opErr *net.OpError
			switch {
			case errors.As(err, &opErr) && opErr.Op == "listen":
				return withFix(err, "spindle auth login --port <free port>",
					"the port must also be registered as http://127.0.0.1:<port>/callback in your Spotify app")
			case err != nil:
				return withFix(err, "spindle auth login",
					fmt.Sprintf("%s must be a redirect URI of your Spotify app (exactly, with 127.0.0.1)", spotify.RedirectURI(port)))
			}
			if err := spotify.StoreToken(cmd.Context(), a.paths.TokenFile(), tok); err != nil {
				return err
			}
			// The login is saved; a failed account check is reported in
			// the document, not as a failure.
			doc, err := a.checkAuth(cmd.Context(), false, false)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("auth.status", doc, nil)
			}
			a.printAuth(doc, "Logged in")
			return nil
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "callback port (default: config redirect_port, else 8765)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the login URL instead of opening a browser")
	return cmd
}

func (a *app) authStatusCmd() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show the saved login, its scopes, and whether Spotify accepts it",
		Long: `Reports the saved login and checks it by reading your account from
Spotify. A refused or expired login is reported, not a failure: the command
fails only when Spotify asked spindle to back off.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			doc, err := a.checkAuth(cmd.Context(), true, force)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("auth.status", doc, nil)
			}
			a.printAuth(doc, "")
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even if it recently asked spindle to back off")
	return cmd
}

func (a *app) authLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Delete the saved token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			removed, err := spotify.RemoveToken(cmd.Context(), a.paths.TokenFile())
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("auth.logout", logoutDoc{Removed: removed, TokenFile: a.paths.TokenFile()}, nil)
			}
			if removed {
				fmt.Fprintln(a.stdout, "Logged out; token deleted.")
			} else {
				fmt.Fprintln(a.stdout, "Not logged in.")
			}
			return nil
		},
	}
}
