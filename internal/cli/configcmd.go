package cli

import (
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
)

// configDoc is urn:spindle:config:2 data.
type configDoc struct {
	Keys  map[string]config.Entry `json:"keys"`
	Paths configPaths             `json:"paths"`
}

// configPaths lists every file and directory spindle uses.
type configPaths struct {
	ConfigFile string `json:"config_file"`
	TokenFile  string `json:"token_file"`
	TokenLock  string `json:"token_lock"`
	Database   string `json:"database"`
	BackupsDir string `json:"backups_dir"`
	SyncLog    string `json:"sync_log"`
	SyncLock   string `json:"sync_lock"`
}

// configChange is urn:spindle:config.change:2 data.
type configChange struct {
	Op                string       `json:"op"`
	Key               string       `json:"key"`
	Changed           bool         `json:"changed"`
	PreviousFileValue any          `json:"previous_file_value"`
	Entry             config.Entry `json:"entry"`
	ConfigFile        string       `json:"config_file"`
}

func (a *app) configCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "config",
		Short: "Show settings and paths; set or unset a key",
		Long: `Settings live in config.json under the config directory. SPINDLE_CLIENT_ID
and SPINDLE_REDIRECT_PORT override the file.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			file, err := config.LoadFile(a.paths)
			if err != nil {
				return err
			}
			entries, err := config.Entries(file)
			if err != nil {
				return err
			}
			doc := configDoc{Keys: map[string]config.Entry{}, Paths: a.configPaths()}
			for _, e := range entries {
				doc.Keys[e.Key] = e
			}
			if a.jsonOut {
				return a.writeDoc("config", doc, nil)
			}
			rows := make([][]string, len(entries))
			for i, e := range entries {
				rows[i] = []string{e.Key, entryValueText(e), entrySourceText(e)}
			}
			a.printTable([]string{"KEY", "VALUE", "SOURCE"}, rows)
			fmt.Fprintln(a.stdout)
			p := doc.Paths
			a.printFields("config", p.ConfigFile, "token", p.TokenFile, "db", p.Database, "backups", p.BackupsDir, "log", p.SyncLog)
			return nil
		},
	}
	cmd.AddCommand(a.configSetCmd(), a.configUnsetCmd())
	return cmd
}

func (a *app) configPaths() configPaths {
	p := a.paths
	return configPaths{ConfigFile: p.ConfigFile(), TokenFile: p.TokenFile(), TokenLock: p.TokenLock(), Database: p.DBFile(),
		BackupsDir: p.BackupDir(), SyncLog: p.LogFile(), SyncLock: p.SyncLock()}
}

// entryValueText shows an entry's value for a person; secrets stay hidden.
func entryValueText(e config.Entry) string {
	switch v := e.Value.(type) {
	case nil:
		if e.Redacted {
			return "(redacted)"
		}
		return ""
	case int:
		return strconv.Itoa(v)
	case string:
		return v
	}
	return fmt.Sprint(e.Value)
}

func entrySourceText(e config.Entry) string {
	switch {
	case e.Source == nil:
		return "unset"
	case *e.Source == config.SourceEnv:
		return "env " + e.Env
	}
	return *e.Source
}

func (a *app) configSetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "set <key> <value>",
		Short: "Set a key: client_id or redirect_port",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.changeConfig(cmd, "set", args[0], args[1])
		},
	}
}

func (a *app) configUnsetCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "unset <key>",
		Short: "Remove a key from config.json",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return a.changeConfig(cmd, "unset", args[0], "")
		},
	}
}

// changeConfig writes one key to config.json (value "" removes it). It
// leaves the file alone when the key already has that value.
func (a *app) changeConfig(cmd *cobra.Command, op, key, value string) error {
	before, err := config.LoadFile(a.paths)
	if err != nil {
		return err
	}
	after := before
	if err := after.Set(key, value); err != nil {
		return usageError(cmd, err)
	}
	k, _ := config.LookupKey(key)
	changed := after != before
	if changed {
		if err := config.Save(a.paths, after); err != nil {
			return err
		}
	}
	entry, err := config.Describe(k, after)
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.writeDoc("config.change", configChange{Op: op, Key: key, Changed: changed,
			PreviousFileValue: config.FileValue(k, before), Entry: entry, ConfigFile: a.paths.ConfigFile()}, nil)
	}
	switch {
	case !changed && op == "unset":
		fmt.Fprintf(a.stdout, "%s was not set; nothing changed.\n", key)
	case !changed:
		fmt.Fprintf(a.stdout, "%s already has that value; nothing changed.\n", key)
	case op == "unset":
		fmt.Fprintf(a.stdout, "Unset %s.\n", key)
	default:
		fmt.Fprintf(a.stdout, "Set %s.\n", key)
	}
	if entry.Source != nil && *entry.Source == config.SourceEnv {
		a.warn("%s is set in the environment and overrides config.json", entry.Env)
	}
	return nil
}
