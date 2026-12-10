package cli

import (
	"fmt"
	"os"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
)

type configEntry struct {
	Key   string `json:"key"`
	Value string `json:"value"`
	// Source is env SPINDLE_..., account (the account's own config.json),
	// shared (the root config.json), default or unset.
	Source      string `json:"source"`
	Description string `json:"description"`
}

type configView struct {
	// Account is empty when several accounts exist and nothing chose one.
	Account config.Selection  `json:"account"`
	Keys    []configEntry     `json:"keys"`
	Paths   map[string]string `json:"paths"`
}

func (a *app) configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show settings and paths; set or unset a key",
		Long: `The keys are the Spotify app's (client_id, redirect_port), so they are shared:
they live in config.json in the root config directory and serve every
account. An account's own config.json (written by config set with an explicit
--account) overrides them for that account. SPINDLE_CLIENT_ID and
SPINDLE_REDIRECT_PORT override both.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			own := config.Config{}
			if a.account.Name != "" {
				var err error
				if own, err = config.LoadFile(a.paths); err != nil {
					return err
				}
			}
			shared, err := config.LoadFile(a.base)
			if err != nil {
				return err
			}
			eff, err := a.config()
			if err != nil {
				return err
			}
			view := configView{Account: a.account, Paths: map[string]string{"shared_config": a.base.ConfigFile()}}
			if a.account.Name != "" {
				view.Paths["account_config"] = a.paths.ConfigFile()
				view.Paths["token"] = a.paths.TokenFile()
				view.Paths["db"] = a.paths.DBFile()
				view.Paths["backup"] = a.paths.BackupDir()
				view.Paths["plans"] = a.plansDir()
			}
			for _, k := range config.Keys {
				v, _ := eff.Get(k.Name)
				ov, _ := own.Get(k.Name)
				sv, _ := shared.Get(k.Name)
				src := "unset"
				switch {
				case os.Getenv(k.Env) != "":
					src = "env " + k.Env
				case ov != "":
					src = "account"
				case sv != "":
					src = "shared"
				case k.Name == "redirect_port":
					v, src = strconv.Itoa(config.DefaultRedirectPort), "default"
				}
				view.Keys = append(view.Keys, configEntry{Key: k.Name, Value: v, Source: src, Description: k.Help})
			}
			if a.jsonOut {
				return a.writeJSON(view)
			}
			rows := make([][]string, len(view.Keys))
			for i, e := range view.Keys {
				rows[i] = []string{e.Key, e.Value, e.Source}
			}
			a.printTable([]string{"KEY", "VALUE", "SOURCE"}, rows)
			fmt.Fprintln(a.stdout)
			account := a.color.dim("none chosen (several exist)")
			if a.account.Name != "" {
				account = view.Account.Name + " " + a.color.dim("("+sourceText(view.Account.Source)+")")
			}
			a.printFields("shared", view.Paths["shared_config"], "account", account, "own config", view.Paths["account_config"],
				"token", view.Paths["token"], "db", view.Paths["db"], "backups", view.Paths["backup"], "plans", view.Paths["plans"])
			return nil
		},
	}
	cmd.AddCommand(optional(a.configSetCmd()), optional(a.configUnsetCmd()))
	return optional(cmd)
}

func (a *app) configSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a key (client_id or redirect_port) for every account, or with --account for that one",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.updateConfig(cmd, args[0], args[1])
		},
	}
}

func (a *app) configUnsetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset <key>",
		Short: "Remove a key from the shared config.json, or with --account from that account's",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.updateConfig(cmd, args[0], "")
		},
	}
}

// updateConfig writes the shared config.json, or the account's own when
// --account names it on this command line.
func (a *app) updateConfig(cmd *cobra.Command, key, value string) error {
	target, scope := a.base, "shared"
	if a.account.Source == config.FromFlag {
		target, scope = a.paths, "account "+a.account.Name
	}
	c, err := config.LoadFile(target)
	if err != nil {
		return err
	}
	if err := c.Set(key, value); err != nil {
		return usageError(cmd, err)
	}
	if err := config.Save(target, c); err != nil {
		return err
	}
	if a.jsonOut {
		return a.writeJSON(map[string]string{"key": key, "status": "saved", "scope": scope, "file": target.ConfigFile()})
	}
	if value == "" {
		fmt.Fprintf(a.stdout, "Unset %s (%s).\n", key, scope)
	} else {
		fmt.Fprintf(a.stdout, "Set %s (%s).\n", key, scope)
	}
	return nil
}
