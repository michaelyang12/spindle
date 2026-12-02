package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/spotify"
)

func (a *app) authCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "Log in to Spotify, check or remove the saved login"}
	cmd.AddCommand(a.authLoginCmd(), a.authStatusCmd(), a.authLogoutCmd())
	return cmd
}

type authStatus struct {
	UserID        string    `json:"user_id"`
	DisplayName   string    `json:"display_name"`
	Scopes        []string  `json:"scopes"`
	MissingScopes []string  `json:"missing_scopes,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`
	TokenFile     string    `json:"token_file"`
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
refreshed automatically.`,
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
			if err != nil {
				return withFix(err, fmt.Sprintf("check that %s is a redirect URI of your Spotify app, then rerun spindle auth login", spotify.RedirectURI(port)))
			}
			if err := spotify.SaveToken(a.paths.TokenFile(), tok); err != nil {
				return err
			}
			return a.printAuthStatus(cmd.Context(), "Logged in")
		},
	}
	cmd.Flags().IntVar(&port, "port", 0, "callback port (default: config redirect_port, else 8765)")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "print the login URL instead of opening a browser")
	return cmd
}

func (a *app) authStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show who is logged in and which scopes were granted",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.printAuthStatus(cmd.Context(), "")
		},
	}
}

func (a *app) printAuthStatus(ctx context.Context, banner string) error {
	client, err := a.spotifyClient()
	if err != nil {
		return err
	}
	me, err := client.Me(ctx)
	if err != nil {
		return err
	}
	tok, err := spotify.LoadToken(a.paths.TokenFile())
	if err != nil {
		return err
	}
	st := authStatus{
		UserID:      me.ID,
		DisplayName: me.DisplayName,
		Scopes:      strings.Fields(tok.Scope),
		ExpiresAt:   tok.ExpiresAt,
		TokenFile:   a.paths.TokenFile(),
	}
	for _, s := range spotify.Scopes {
		if !slices.Contains(st.Scopes, s) {
			st.MissingScopes = append(st.MissingScopes, s)
		}
	}
	if a.jsonOut {
		return a.writeJSON(st)
	}
	if banner != "" {
		fmt.Fprintln(a.stdout, banner)
	}
	a.printFields(
		"user", fmt.Sprintf("%s (%s)", st.DisplayName, st.UserID),
		"scopes", strings.Join(st.Scopes, " "),
		"missing", strings.Join(st.MissingScopes, " "),
		"expires", st.ExpiresAt.Local().Format(time.RFC3339),
		"token", st.TokenFile,
	)
	if len(st.MissingScopes) > 0 {
		fmt.Fprintln(a.stdout, "-- Some scopes are missing. Fix: spindle auth login")
	}
	return nil
}

func (a *app) authLogoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logout",
		Short: "Delete the saved token",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			err := os.Remove(a.paths.TokenFile())
			removed := err == nil
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]bool{"removed": removed})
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
