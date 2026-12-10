package cli

import (
	"fmt"
	"os"
	"slices"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
)

type configEntry struct {
	Key         string `json:"key"`
	Value       string `json:"value"`
	Source      string `json:"source"`
	Description string `json:"description"`
}

type configView struct {
	Account config.Selection  `json:"account"`
	Keys    []configEntry     `json:"keys"`
	Paths   map[string]string `json:"paths"`
}

func (a *app) configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show settings and paths; set or unset a key",
		Long: `Settings live in config.json under the account's config directory.
SPINDLE_CLIENT_ID and SPINDLE_REDIRECT_PORT override the file. An account
other than default uses the default account's keys for those it leaves
unset, so one Spotify app (client ID) serves every account.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, err := config.LoadFile(a.paths)
			if err != nil {
				return err
			}
			_, inherited, err := a.configFile()
			if err != nil {
				return err
			}
			eff, err := a.config()
			if err != nil {
				return err
			}
			view := configView{Account: a.account, Paths: map[string]string{
				"config": a.paths.ConfigFile(),
				"token":  a.paths.TokenFile(),
				"db":     a.paths.DBFile(),
				"backup": a.paths.BackupDir(),
			}}
			for _, k := range config.Keys {
				v, _ := eff.Get(k.Name)
				fv, _ := file.Get(k.Name)
				src := "unset"
				switch {
				case os.Getenv(k.Env) != "":
					src = "env " + k.Env
				case fv != "":
					src = "file"
				case slices.Contains(inherited, k.Name):
					src = "default account"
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
			a.printFields("account", view.Account.Name+" "+a.color.dim("("+sourceText(view.Account.Source)+")"), "config", view.Paths["config"], "token", view.Paths["token"], "db", view.Paths["db"], "backups", view.Paths["backup"])
			return nil
		},
	}
	cmd.AddCommand(a.configSetCmd(), a.configUnsetCmd())
	return cmd
}

func (a *app) configSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a key: client_id or redirect_port",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.updateConfig(cmd, args[0], args[1])
		},
	}
}

func (a *app) configUnsetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset <key>",
		Short: "Remove a key from config.json",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.updateConfig(cmd, args[0], "")
		},
	}
}

func (a *app) updateConfig(cmd *cobra.Command, key, value string) error {
	c, err := config.LoadFile(a.paths)
	if err != nil {
		return err
	}
	if err := c.Set(key, value); err != nil {
		return usageError(cmd, err)
	}
	if err := config.Save(a.paths, c); err != nil {
		return err
	}
	if a.jsonOut {
		return a.writeJSON(map[string]string{"key": key, "status": "saved"})
	}
	if value == "" {
		fmt.Fprintf(a.stdout, "Unset %s.\n", key)
	} else {
		fmt.Fprintf(a.stdout, "Set %s.\n", key)
	}
	return nil
}
