package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
	"github.com/michaelyang12/spindle/schemas"
)

// clock returns the current time; tests fix it.
func (a *app) clock() time.Time {
	if a.now != nil {
		return a.now()
	}
	return time.Now()
}

// writeDoc prints a contract 2 result document for the named output schema.
// fresh nil means the freshness of the data kinds the command reads.
func (a *app) writeDoc(schema string, data any, fresh *contract.Freshness) error {
	return a.writeDocAt(schema, data, a.evalTime(), fresh)
}

// writeDocAt is writeDoc for data evaluated at asOf.
func (a *app) writeDocAt(schema string, data any, asOf time.Time, fresh *contract.Freshness) error {
	if fresh == nil {
		f, err := a.metaFreshness(asOf)
		if err != nil {
			return err
		}
		fresh = f
	}
	return a.writeJSON(contract.NewDocument(schema, data, asOf, a.clock(), fresh))
}

// metaFreshness is meta.freshness (G1): the kinds the running command reads
// (its manifest entry's reads_kinds), as the open database has them; nil
// for commands that read no synced data, and for sync, which reports
// freshness in its data.
func (a *app) metaFreshness(asOf time.Time) (*contract.Freshness, error) {
	path := commandOf(append([]string{"spindle"}, a.argv...))
	spec, ok := contract.FindCommand(path)
	if !ok || path == "sync" || len(spec.Effects.ReadsKinds) == 0 || a.db == nil {
		return nil, nil
	}
	return store.Freshness(context.Background(), a.db, asOf, spec.Effects.ReadsKinds...)
}

func (a *app) contractCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "contract",
		Short: "Describe spindle's machine contract: commands, effects, codes, schemas",
		Long: `contract prints the manifest of spindle's machine contract: every
command with its arguments, flags, effects (Spotify calls and quota
buckets, database access, locks, idempotency, whether it needs the
person's OK) and error codes; every schema; the error and exit-code
tables; the quota model and sync policy. docs/contract explains it.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cmd.Root().InitDefaultCompletionCmd()
			m := a.manifest(cmd.Root())
			if a.jsonOut {
				return a.writeDoc("contract", m, nil)
			}
			rows := make([][]string, 0, len(m.Commands))
			for _, c := range m.Commands {
				ask := ""
				if c.Effects.RequiresConfirmation {
					ask = "yes"
				}
				rows = append(rows, []string{strings.Join(c.Path, " "), c.Effects.Spotify.Calls, c.Effects.DB.Access, ask, strings.Join(c.OutputSchemas, " ")})
			}
			a.printTable([]string{"COMMAND", "SPOTIFY", "DB", "ASK", "SCHEMAS"}, rows)
			fmt.Fprintf(a.stdout, "\ncontract %s; spindle contract --json for everything, spindle contract schema <name> for one schema\n", contract.Version)
			return nil
		},
	}
	cmd.AddCommand(&cobra.Command{
		Use:   "schema <name>",
		Short: "Print one JSON Schema by name (plan.check) or URN",
		Args:  cobra.ExactArgs(1),
		RunE: func(_ *cobra.Command, args []string) error {
			data, info, err := schemas.Read(args[0])
			if err != nil {
				names := make([]string, 0)
				for _, s := range schemas.All() {
					names = append(names, s.Name)
				}
				return &cliError{err: relabel(fmt.Sprintf("no schema named %q", args[0]), &store.NotFoundError{Kind: "schema", Query: args[0], ByID: true}),
					fix: "spindle contract", note: "schemas: " + strings.Join(names, ", ")}
			}
			if !a.jsonOut {
				_, err := a.stdout.Write(data)
				return err
			}
			return a.writeDoc("contract.schema", struct {
				Name   string          `json:"name"`
				URN    string          `json:"urn"`
				Schema json.RawMessage `json:"schema"`
			}{info.Name, info.URN, compactJSON(data)}, nil)
		},
	})
	return cmd
}

func compactJSON(data []byte) json.RawMessage {
	var b bytes.Buffer
	if json.Compact(&b, data) != nil {
		return data
	}
	return b.Bytes()
}

// manifest builds the contract manifest from the command tree and the
// contract's command table.
func (a *app) manifest(root *cobra.Command) contract.Manifest {
	var cmds []contract.Command
	for _, c := range runnable(root) {
		path := commandPath(c)
		spec, ok := contract.FindCommand(path)
		if !ok {
			continue // TestManifestCoversEveryCommand catches this
		}
		outputs := make([]string, 0, len(spec.Outputs))
		for _, o := range spec.Outputs {
			outputs = append(outputs, schemas.OutputURN(o))
		}
		slices.Sort(outputs)
		inputs := append([]string{}, spec.InputSchemas...)
		slices.Sort(inputs)
		argList := spec.Args
		if argList == nil {
			argList = []contract.Arg{}
		}
		cmds = append(cmds, contract.Command{
			Path: spec.Words(), Summary: c.Short, Args: argList, Flags: flagsOf(c), Effects: spec.Effects,
			InputSchemas: inputs, OutputSchemas: outputs, JSONExempt: spec.JSONExempt, ErrorCodes: spec.ErrorCodes(),
		})
	}
	slices.SortFunc(cmds, func(x, y contract.Command) int {
		return strings.Compare(strings.Join(x.Path, " "), strings.Join(y.Path, " "))
	})
	return contract.Manifest{
		Contract:        contract.Version,
		Invocation:      contract.TheInvocation,
		Commands:        cmds,
		Schemas:         contract.SchemaEntries(),
		ErrorCodes:      contract.ErrorCodeTable(),
		ExitCodes:       contract.ExitCodeTable(),
		QuotaModel:      contract.TheQuotaModel,
		SyncPolicy:      syncPolicy(),
		RetryDefaults:   retryDefaults(),
		MatchKeyVersion: contract.MatchKeyVersion,
		InputFormats:    contract.InputFormats(),
		Env:             contract.TheEnv,
	}
}

// runnable lists the commands a person can run, depth first. The
// completion subtree counts as one command.
func runnable(root *cobra.Command) []*cobra.Command {
	var out []*cobra.Command
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		for _, sub := range c.Commands() {
			if sub.Hidden || !sub.IsAvailableCommand() && sub.Name() != "help" {
				continue
			}
			if sub.Name() == "completion" && sub.Parent() == root {
				out = append(out, sub)
				continue
			}
			if sub.Runnable() && !isHelpTopic(sub) && sub.Annotations["group"] != "true" {
				out = append(out, sub)
			}
			walk(sub)
		}
	}
	walk(root)
	return out
}

func isHelpTopic(c *cobra.Command) bool { return c.Annotations["help_topic"] == "true" }

// commandPath is a command's words after "spindle".
func commandPath(c *cobra.Command) string {
	return strings.TrimPrefix(strings.TrimPrefix(c.CommandPath(), c.Root().Name()), " ")
}

var flagChoices = map[string][]string{
	"--only":  syncer.Steps,
	"--range": {"short", "medium", "long"},
}

func flagsOf(c *cobra.Command) []contract.Flag {
	seen := map[string]bool{}
	var out []contract.Flag
	add := func(f *pflag.Flag) {
		if seen[f.Name] || f.Hidden {
			return
		}
		seen[f.Name] = true
		name := "--" + f.Name
		var short *string
		if f.Shorthand != "" {
			s := "-" + f.Shorthand
			short = &s
		}
		override := slices.Contains(contract.Overrides, name)
		out = append(out, contract.Flag{
			Name: name, Shorthand: short, ValueType: flagType(f), Choices: flagChoices[name], Default: flagDefault(f),
			Override: override, RequiresConfirmation: override, Description: f.Usage,
		})
	}
	c.LocalFlags().VisitAll(add)
	c.InheritedFlags().VisitAll(add)
	if c.Flags().Lookup("help") == nil {
		add(&pflag.Flag{Name: "help", Shorthand: "h", Value: boolValue(false), DefValue: "false", Usage: "help for " + c.Name()})
	}
	slices.SortFunc(out, func(x, y contract.Flag) int { return strings.Compare(x.Name, y.Name) })
	return out
}

type boolValue bool

func (b boolValue) String() string   { return strconv.FormatBool(bool(b)) }
func (b boolValue) Set(string) error { return nil }
func (b boolValue) Type() string     { return "bool" }

func flagType(f *pflag.Flag) string {
	switch f.Value.Type() {
	case "bool":
		return "bool"
	case "int", "int64", "uint", "uint64":
		return "integer"
	case "stringSlice", "stringArray":
		return "string_list"
	case "duration":
		return "duration"
	}
	if f.Name == "output" {
		return "path"
	}
	return "string"
}

func flagDefault(f *pflag.Flag) any {
	switch flagType(f) {
	case "bool":
		b, _ := strconv.ParseBool(f.DefValue)
		return b
	case "integer":
		n, err := strconv.Atoi(f.DefValue)
		if err != nil {
			return nil
		}
		return n
	case "string_list":
		return nil
	}
	if f.DefValue == "" {
		return nil
	}
	return f.DefValue
}

func syncPolicy() contract.SyncPolicy {
	every := map[string]time.Duration{"plays": 0, "library": syncer.LibraryEvery, "playlists": syncer.PlaylistsEvery, "top": syncer.TopEvery}
	steps := make([]contract.SyncPolicyStep, 0, len(syncer.Steps))
	for _, s := range syncer.Steps {
		steps = append(steps, contract.SyncPolicyStep{
			Step: s, MinIntervalSeconds: int(every[s] / time.Second),
			ReadsKinds: contract.StepKinds[s], Buckets: contract.StepBuckets[s],
		})
	}
	return contract.SyncPolicy{Steps: steps, ArtistLookupsPerRun: syncer.DefaultArtistLookups}
}

func retryDefaults() contract.RetryDefaults {
	return contract.RetryDefaults{
		RateLimitSeconds:        int(syncer.DefaultRateLimitWait / time.Second),
		QuotaSeconds:            int(syncer.DefaultQuotaWait / time.Second),
		PollSeconds:             60,
		SyncLockWaitMS:          int(lockWait / time.Millisecond),
		TokenLockWaitMS:         int(spotify.TokenLockWait / time.Millisecond),
		BusyTimeoutMS:           store.BusyTimeoutMS,
		MaxInProcessWaitSeconds: int(spotify.DefaultMaxWait / time.Second),
	}
}

func (a *app) versionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the versions of spindle, its contract and its database",
		Args:  cobra.NoArgs,
		RunE: func(*cobra.Command, []string) error {
			v := a.versionInfo()
			if a.jsonOut {
				return a.writeDoc("version", v, nil)
			}
			fmt.Fprintf(a.stdout, "spindle %s\ncontract %s\ndatabase %s (%s)\n", v.Version, v.Contract, v.Database.Path, v.Database.Status)
			return nil
		},
	}
}

type versionInfo struct {
	Version   string  `json:"version"`
	Commit    *string `json:"commit"`
	GoVersion string  `json:"go_version"`
	Platform  struct {
		OS   string `json:"os"`
		Arch string `json:"arch"`
	} `json:"platform"`
	Contract        string                 `json:"contract"`
	Database        databaseVersion        `json:"database"`
	InputFormats    []contract.InputFormat `json:"input_formats"`
	MatchKeyVersion int                    `json:"match_key_version"`
}

type databaseVersion struct {
	Path             string `json:"path"`
	Exists           bool   `json:"exists"`
	SchemaVersion    *int   `json:"schema_version"`
	SupportedVersion int    `json:"supported_version"`
	Status           string `json:"status"`
}

func (a *app) versionInfo() versionInfo {
	v := versionInfo{Version: versionString(), GoVersion: runtime.Version(), Contract: contract.Version,
		InputFormats: contract.InputFormats(), MatchKeyVersion: contract.MatchKeyVersion}
	v.Platform.OS, v.Platform.Arch = a.goos, runtime.GOARCH
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				rev := s.Value
				v.Commit = &rev
			}
		}
	}
	supported := store.SchemaVersion()
	db := databaseVersion{Path: a.paths.DBFile(), SupportedVersion: supported, Status: "no_database"}
	if n, err := store.ReadSchemaVersion(db.Path); err == nil {
		db.Exists, db.SchemaVersion = true, &n
		switch {
		case n == supported:
			db.Status = "current"
		case n < supported:
			db.Status = "migration_required"
		default:
			db.Status = "newer"
		}
	} else if !errors.Is(err, store.ErrNoDatabase) {
		db.Exists, db.Status = true, "migration_required"
		zero := 0
		db.SchemaVersion = &zero
	}
	v.Database = db
	return v
}

// helpDoc is the data of a help document.
type helpDoc struct {
	Topic     *string `json:"topic"`
	MediaType string  `json:"media_type"`
	Text      string  `json:"text"`
}

// jsonHelp wraps a help function: with --json it captures the text and
// prints a help document instead.
func (a *app) jsonHelp(mediaType string, help func(*cobra.Command, []string)) func(*cobra.Command, []string) {
	return func(c *cobra.Command, args []string) {
		if !a.jsonOut {
			help(c, args)
			return
		}
		var buf bytes.Buffer
		c.SetOut(&buf)
		help(c, args)
		c.SetOut(a.stdout)
		var topic *string
		if p := commandPath(c); p != "" {
			topic = &p
		}
		if err := a.writeDoc("help", helpDoc{Topic: topic, MediaType: mediaType, Text: buf.String()}, nil); err != nil {
			fmt.Fprintln(a.stderr, err)
		}
	}
}

// helpCmd replaces cobra's help command so that an unknown topic is a
// usage error rather than help text and exit 0.
func helpCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "help [topic]",
		Short: "Help about any command, or a help topic (agents, skill)",
		RunE: func(c *cobra.Command, args []string) error {
			target, rest, err := c.Root().Find(args)
			if err != nil || target == nil || len(rest) > 0 {
				var topics []string
				for _, sub := range c.Root().Commands() {
					if sub.IsAvailableCommand() || isHelpTopic(sub) {
						topics = append(topics, sub.Name())
					}
				}
				return &cliError{err: fmt.Errorf("unknown help topic %q", strings.Join(args, " ")), fix: "spindle help",
					note: "topics: " + strings.Join(topics, ", "), code: contract.UnknownHelpTopic, details: map[string]any{"topics": topics}}
			}
			return target.Help()
		},
	}
}
