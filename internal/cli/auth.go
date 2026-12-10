package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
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
	Account       string    `json:"account"`
	UserID        string    `json:"user_id"`
	DisplayName   string    `json:"display_name"`
	Scopes        []string  `json:"scopes"`
	MissingScopes []string  `json:"missing_scopes,omitempty"`
	ExpiresAt     time.Time `json:"expires_at"`
	TokenFile     string    `json:"token_file"`
	// DatabaseUserID is set when the account's database holds another
	// user's library: commands that call Spotify refuse until fixed.
	DatabaseUserID string `json:"database_user_id,omitempty"`
}

func (a *app) authLoginCmd() *cobra.Command {
	var port int
	var noBrowser bool
	cmd := &cobra.Command{
		Use:         "login",
		Annotations: map[string]string{accountCreates: "yes"},
		Short:       "Log in through the browser (PKCE) and save the token; logging in to a new --account creates it",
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
			var opErr *net.OpError
			switch {
			case errors.As(err, &opErr) && opErr.Op == "listen":
				return withFix(err, "spindle auth login --port <free port>",
					"the port must also be registered as http://127.0.0.1:<port>/callback in your Spotify app")
			case err != nil:
				return withFix(err, "spindle auth login",
					fmt.Sprintf("%s must be a redirect URI of your Spotify app (exactly, with 127.0.0.1)", spotify.RedirectURI(port)))
			}
			// Whose login it is decides whether it may join this account's
			// database. If Spotify does not say, it is saved unchecked: every
			// command that calls Spotify with the database checks it first.
			me, meErr := a.loginUser(cmd.Context(), tok)
			if meErr == nil {
				if err := a.checkLoginOwner(cmd.Context(), me); err != nil {
					return err
				}
				tok.UserID, tok.DisplayName = me.ID, me.DisplayName
			}
			if err := spotify.StoreToken(cmd.Context(), a.paths.TokenFile(), tok); err != nil {
				return err
			}
			err = meErr
			if err == nil {
				err = a.printAuthStatus(cmd.Context(), "Logged in", me)
			}
			if err != nil {
				// The token is saved; checking it is advisory.
				e := explain(err, "spindle auth login")
				fmt.Fprintf(a.stderr, "%s logged in, but checking the account failed: %s\n", a.errColor.yellow("warning:"), e.Error)
				if e.Note != "" {
					fmt.Fprintf(a.stderr, "%s %s\n", a.errColor.yellow("note:"), e.Note)
				}
				if a.jsonOut {
					return a.writeJSON(map[string]any{"logged_in": true, "token_file": a.paths.TokenFile(), "warning": e.Error})
				}
			}
			return nil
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
			return a.printAuthStatus(cmd.Context(), "", nil)
		},
	}
}

// printAuthStatus shows the saved login; me is its user, asked for when nil.
func (a *app) printAuthStatus(ctx context.Context, banner string, me *spotify.User) error {
	if me == nil {
		client, err := a.loginClient()
		if err != nil {
			return err
		}
		if me, err = client.Me(ctx); err != nil {
			return err
		}
	}
	tok, err := spotify.LoadToken(a.paths.TokenFile())
	if err != nil {
		return err
	}
	if tok.UserID == "" && me.ID != "" {
		if err := spotify.RecordUser(ctx, a.paths.TokenFile(), me); err != nil {
			return err
		}
	}
	owner, ownerName, _ := dbOwner(ctx, a.paths.DBFile())
	st := authStatus{
		Account:     a.account.Name,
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
	if owner != "" && owner != me.ID {
		st.DatabaseUserID = owner
	}
	if a.jsonOut {
		return a.writeJSON(st)
	}
	if banner != "" {
		fmt.Fprintln(a.stdout, a.color.green(banner))
	}
	a.printFields(
		"account", st.Account,
		"user", a.color.bold(st.DisplayName)+" "+a.color.dim("("+st.UserID+")"),
		"scopes", strings.Join(st.Scopes, " "),
		"missing", a.color.red(strings.Join(st.MissingScopes, " ")),
		"expires", st.ExpiresAt.Local().Format(time.RFC3339),
		"token", st.TokenFile,
	)
	if len(st.MissingScopes) > 0 {
		a.warn("some scopes are missing; fix: %s", a.color.command(a.withAccount("spindle auth login")))
	}
	if st.DatabaseUserID != "" {
		a.warn("this account's database holds the library of %s, not this login's; commands that call Spotify refuse until you log in as them (%s)",
			userText(spotify.User{ID: owner, DisplayName: ownerName}), a.color.command(a.withAccount("spindle auth login")))
	}
	return nil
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
