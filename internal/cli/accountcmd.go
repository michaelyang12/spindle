package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) accountCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "account",
		Short: "List accounts (one per Spotify user) and choose the one commands use",
		Long: `Each account has its own Spotify login, settings, database, backups, log and
scheduled job, so two people can use spindle on one computer. The default
account keeps its files where they always were; others live under
accounts/<name> in the config and data directories.

A command uses --account <name> when given, else $` + config.AccountEnv + `, else the
account spindle account use saved, else default. There is no create step:
spindle auth login --account <name> creates the account. An account without
its own client_id uses the default account's (one Spotify app serves all;
add each person under User Management in the app's dashboard).`,
	}
	cmd.AddCommand(a.accountLsCmd(), a.accountUseCmd())
	return cmd
}

// accountInfo describes one account for spindle account ls.
type accountInfo struct {
	Name string `json:"name"`
	// Active marks the account this command used; Source says why.
	Active bool   `json:"active"`
	Source string `json:"source,omitempty"`
	// Saved marks the account spindle account use chose.
	Saved bool `json:"saved"`
	// User is who the database belongs to (sync records it), else who the
	// login is for.
	UserID      string `json:"user_id,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	LoginUserID string `json:"login_user_id,omitempty"`
	LoggedIn    bool   `json:"logged_in"`
	// ClientID is where the client ID comes from: own, default account, or
	// none.
	ClientID string `json:"client_id"`
	Database string `json:"database,omitempty"`
	Exists   bool   `json:"exists"`
}

func (a *app) accountLsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "ls",
		Short: "List accounts: who each is logged in as, and which one commands use",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			infos, err := a.accounts(cmd.Context())
			if err != nil {
				return err
			}
			rows := make([][]string, len(infos))
			for i, in := range infos {
				active := ""
				if in.Active {
					active = "* " + sourceText(in.Source)
				}
				user := in.DisplayName
				if user == "" {
					user = in.UserID
				}
				if in.LoginUserID != "" && in.UserID != "" && in.LoginUserID != in.UserID {
					user += " " + a.color.red("(login is for "+in.LoginUserID+")")
				}
				db := "none yet"
				if in.Database != "" {
					db = in.Database
				}
				rows[i] = []string{in.Name, active, user, yesNo(in.LoggedIn), in.ClientID, db}
			}
			return printList(a, []string{"ACCOUNT", "IN USE", "USER", "LOGGED IN", "CLIENT ID", "DATABASE"}, rows, infos, len(infos), "")
		},
	}
}

// accounts describes every account, plus the one in use if it has no
// folders yet.
func (a *app) accounts(ctx context.Context) ([]accountInfo, error) {
	names, err := config.ListAccounts(a.base)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(names, a.account.Name) {
		names = append(names, a.account.Name)
	}
	saved, err := config.LoadCurrent(a.base)
	if err != nil {
		return nil, err
	}
	if saved == "" {
		saved = config.DefaultAccount
	}
	baseCfg, err := config.LoadFile(a.base)
	if err != nil {
		return nil, err
	}
	infos := make([]accountInfo, 0, len(names))
	for _, name := range names {
		p := a.base.Account(name)
		in := accountInfo{Name: name, Saved: name == saved, Exists: config.AccountExists(a.base, name), ClientID: "none"}
		if name == a.account.Name {
			in.Active, in.Source = true, a.account.Source
		}
		cfg, err := config.LoadFile(p)
		if err != nil {
			return nil, err
		}
		switch {
		case cfg.ClientID != "":
			in.ClientID = "own"
		case name != config.DefaultAccount && baseCfg.ClientID != "":
			in.ClientID = "default account"
		}
		if tok, err := spotify.LoadToken(p.TokenFile()); err == nil {
			in.LoggedIn = true
			in.LoginUserID = tok.UserID
			in.UserID, in.DisplayName = tok.UserID, tok.DisplayName
		}
		if id, name, err := dbOwner(ctx, p.DBFile()); err == nil {
			in.Database = p.DBFile()
			if id != "" {
				in.UserID, in.DisplayName = id, name
			}
		}
		infos = append(infos, in)
	}
	return infos, nil
}

// dbOwner reads which Spotify user a database belongs to, without
// migrating it. It fails with store.ErrNoDatabase when there is none.
func dbOwner(ctx context.Context, path string) (id, name string, err error) {
	db, err := store.OpenReadOnly(path)
	if err != nil {
		return "", "", err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT key, value FROM sync_state WHERE key IN ('me.id', 'me.display_name')`)
	if err != nil {
		// A database too new or too old to have sync_state still exists.
		return "", "", nil
	}
	defer rows.Close()
	for rows.Next() {
		var k, v string
		if err := rows.Scan(&k, &v); err != nil {
			return "", "", err
		}
		if k == "me.id" {
			id = v
		} else {
			name = v
		}
	}
	return id, name, rows.Err()
}

func (a *app) accountUseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "use <name>",
		Short: "Make commands use this account when neither --account nor " + config.AccountEnv + " names one",
		Long: `Saves the account commands use from now on, for everyone using this computer
login: --account and ` + config.AccountEnv + ` still override it. spindle account use
default goes back to the default account. The account need not exist yet:
spindle auth login creates it. Scheduled jobs keep the account they were
installed for.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if err := config.ValidAccountName(name); err != nil {
				return usageError(cmd, err)
			}
			if err := config.SaveCurrent(a.base, name); err != nil {
				return err
			}
			p := a.base.Account(name)
			_, tokErr := spotify.LoadToken(p.TokenFile())
			loggedIn := tokErr == nil
			env := strings.TrimSpace(os.Getenv(config.AccountEnv))
			if a.jsonOut {
				return a.writeJSON(map[string]any{"account": name, "saved": true, "exists": config.AccountExists(a.base, name),
					"logged_in": loggedIn, "overridden_by_env": env != "" && env != name})
			}
			fmt.Fprintf(a.stdout, "Commands now use account %s.\n", a.color.bold(name))
			if env != "" && env != name {
				a.warn("%s=%s overrides it in this shell", config.AccountEnv, env)
			}
			if !loggedIn && errors.Is(tokErr, spotify.ErrNotLoggedIn) {
				login := "spindle auth login"
				if name != config.DefaultAccount {
					login += " --account " + name
				}
				fmt.Fprintf(a.stdout, "It has no Spotify login yet; log in with: %s\n", a.color.command(login))
			}
			return nil
		},
	}
}
