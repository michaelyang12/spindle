package cli

import (
	"context"
	"errors"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/schedule"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

var version = "dev"

// app carries what every command needs. Tests build one with fake endpoints.
type app struct {
	paths  config.Paths
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	jsonOut bool
	// logStamp prefixes error lines; sync --quiet sets it to a timestamp
	// because its output goes to the scheduled job's log.
	logStamp string
	// color styles stdout and errColor stderr; both are off unless the
	// stream is a terminal. width is stdout's terminal width, 0 when unknown.
	color    style
	errColor style
	width    int

	spotifyAPI      string
	spotifyAccounts string
	httpClient      *http.Client
	spotifySleep    func(context.Context, time.Duration) error
	openBrowser     func(string) error
	goos            string
	executable      func() (string, error)
	newLaunchd      func() (*schedule.Launchd, error)

	db *store.DB
	// asOf is --as-of, the evaluation time; nil means now.
	asOf *time.Time
	// now is the clock; nil means time.Now.
	now func() time.Time

	docs Docs

	// argv is the invocation without the program name, for retry actions.
	argv []string
	// partial is the work a failing command did, reported in its error.
	partial *contract.Partial
	// sig is the name of the signal that interrupted the run, if one did.
	sig atomic.Value
}

// signal names the signal that interrupted the run, or "".
func (a *app) signal() string {
	s, _ := a.sig.Load().(string)
	return s
}

// Docs are the agent instructions built into the binary.
type Docs struct {
	Agents string
	Skill  string
}

func defaultApp() (*app, error) {
	paths, err := config.DefaultPaths()
	if err != nil {
		return nil, err
	}
	return &app{
		paths:       paths,
		stdout:      os.Stdout,
		stderr:      os.Stderr,
		openBrowser: openBrowser,
		goos:        runtime.GOOS,
		executable:  os.Executable,
		newLaunchd:  schedule.NewLaunchd,
		color:       style{colorFor(os.Stdout, os.Getenv)},
		errColor:    style{colorFor(os.Stderr, os.Getenv)},
		width:       widthOf(os.Stdout),
	}, nil
}

func (a *app) launchd() (*schedule.Launchd, error) {
	if a.newLaunchd == nil {
		return nil, errors.New("launchd is not available")
	}
	return a.newLaunchd()
}

// Execute runs the CLI and returns the process exit code.
func Execute(docs Docs) int {
	a, err := defaultApp()
	if err != nil {
		os.Stderr.WriteString("error: " + err.Error() + "\n")
		return 1
	}
	a.docs = docs
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigs)
	go func() {
		if s, ok := <-sigs; ok {
			name := "SIGINT"
			if s == syscall.SIGTERM {
				name = "SIGTERM"
			}
			a.sig.Store(name)
			cancel()
		}
	}()
	return a.run(ctx, os.Args[1:])
}

// jsonFlag reads --json from args as pflag will: every spelling of a bool
// it accepts ("--json", "--json=1", "--json=True", "--json=f", ...), the
// last one winning, up to "--". A value pflag will refuse changes nothing.
func jsonFlag(args []string, current bool) bool {
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--json" {
			current = true
		} else if v, ok := strings.CutPrefix(arg, "--json="); ok {
			if b, err := strconv.ParseBool(v); err == nil {
				current = b
			}
		}
	}
	return current
}

func (a *app) run(ctx context.Context, args []string) int {
	root := a.rootCmd()
	// Errors cobra raises before parsing flags must honour --json too.
	a.jsonOut = jsonFlag(args, a.jsonOut)
	a.argv = slices.Clone(args)
	if err := commandFirst(root, args); err != nil {
		return a.printError(err, nil)
	}
	if a.jsonOut && slices.Contains(args, "--version") {
		if c, _, err := root.Find(args); err == nil && c == root {
			args = []string{"version", "--json"}
		}
	}
	root.SetArgs(args)
	if a.stdin != nil {
		root.SetIn(a.stdin)
	}
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	cmd, err := root.ExecuteContextC(ctx)
	a.close()
	store.SetAsOf(time.Time{})
	if err == nil {
		return 0
	}
	if cmd == nil {
		cmd = root
	}
	if se, ok := errors.AsType[*subcommandError](err); ok {
		err = se.err
	}
	if strings.HasPrefix(err.Error(), "unknown command") {
		err = usageError(cmd, err)
	}
	return a.printError(err, a.partial)
}

// versionString is the release version set at build time, or the module
// version go install records.
func versionString() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

// commandFirst refuses flags written before the end of the command
// (spindle --json plan apply x): permission rules for agents match commands
// by their first words, so a command must start with its full name.
func commandFirst(root *cobra.Command, args []string) error {
	cmd, _, err := root.Find(args)
	if err != nil || cmd == root {
		return nil
	}
	var path []*cobra.Command
	for c := cmd; c != root; c = c.Parent() {
		path = append([]*cobra.Command{c}, path...)
	}
	in := func(c *cobra.Command, arg string) bool { return arg == c.Name() || slices.Contains(c.Aliases, arg) }
	ok := len(args) >= len(path)
	for i := 0; ok && i < len(path); i++ {
		ok = in(path[i], args[i])
	}
	if ok {
		return nil
	}
	words := strings.Fields(cmd.CommandPath())
	j := 0
	for _, arg := range args {
		if j < len(path) && in(path[j], arg) {
			j++
			continue
		}
		words = append(words, store.ShellQuote(arg))
	}
	return &cliError{err: fmt.Errorf("put flags after the command: %s", cmd.CommandPath()), fix: strings.Join(words, " "), code: contract.Usage}
}

// guardUsage makes every argument and flag error name the help command, and
// gives command groups an error for unknown subcommands (cobra would print
// help and exit 0).
func guardUsage(cmd *cobra.Command) {
	cmd.SetFlagErrorFunc(func(c *cobra.Command, err error) error { return usageError(c, err) })
	if cmd.Args != nil {
		validate := cmd.Args
		cmd.Args = func(c *cobra.Command, args []string) error {
			if err := validate(c, args); err != nil {
				return usageError(c, err)
			}
			return nil
		}
	}
	if cmd.HasSubCommands() && cmd.RunE == nil && cmd.Run == nil && cmd.HasParent() {
		if cmd.Annotations == nil {
			cmd.Annotations = map[string]string{}
		}
		cmd.Annotations["group"] = "true"
		cmd.RunE = func(c *cobra.Command, args []string) error {
			if len(args) > 0 {
				return usageError(c, fmt.Errorf("unknown command %q for %q", args[0], c.CommandPath()))
			}
			var subs []string
			for _, sub := range c.Commands() {
				if sub.IsAvailableCommand() {
					subs = append(subs, sub.Name())
				}
			}
			return &cliError{err: fmt.Errorf("%s needs a subcommand: %s", c.CommandPath(), strings.Join(subs, ", ")),
				code: contract.Usage, fix: c.CommandPath() + " --help", details: map[string]any{"subcommands": subs}}
		}
	}
	for _, sub := range cmd.Commands() {
		guardUsage(sub)
	}
}

func (a *app) rootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "spindle",
		Short: "Your Spotify library in SQLite, for taste analysis and safe playlist building",
		Long: `spindle copies your Spotify library into a local SQLite database,
records judgments about your music, and edits opted-in playlists through
reviewed plan files.

Start with: spindle config set client_id <id>, spindle auth login, spindle sync.
Setup guide: https://github.com/michaelyang12/spindle#setup
Agents: spindle help agents.`,
		Version:       versionString(),
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.PersistentFlags().BoolVar(&a.jsonOut, "json", false, "print JSON instead of a table")
	root.AddCommand(
		a.authCmd(),
		a.configCmd(),
		a.syncCmd(),
		a.migrateCmd(),
		a.scheduleCmd(),
		a.profileCmd(),
		a.topCmd(),
		a.findCmd(),
		a.resolveCmd(),
		a.tagCmd(),
		a.noteCmd(),
		a.vocabCmd(),
		a.exportCmd(),
		a.playlistCmd(),
		a.planCmd(),
		a.undoCmd(),
		a.auditCmd(),
		a.schemaCmd(),
		a.sqlCmd(),
		a.showCmd(),
		a.contractCmd(),
		a.versionCmd(),
		a.docTopic("agents", "Instructions and playbooks for AI agents driving spindle (AGENTS.md)", a.docs.Agents),
		a.docTopic("skill", "A Claude Code skill that points agents at those instructions (SKILL.md)", a.docs.Skill),
	)
	a.addAsOfFlags(root)
	root.SetHelpCommand(helpCmd())
	root.InitDefaultHelpCmd()
	root.SetHelpFunc(a.jsonHelp("text/plain", root.HelpFunc()))
	guardUsage(root)
	return root
}

// docTopic is a help topic (spindle help <name>) that prints text as is.
func (a *app) docTopic(name, short, text string) *cobra.Command {
	c := &cobra.Command{Use: name, Short: short, Annotations: map[string]string{"help_topic": "true"}}
	c.SetHelpFunc(a.jsonHelp("text/markdown", func(c *cobra.Command, _ []string) { io.WriteString(c.OutOrStdout(), text) }))
	return c
}

func (a *app) close() {
	if a.db != nil {
		a.db.Close()
		a.db = nil
	}
}

func (a *app) config() (config.Config, error) {
	return config.Load(a.paths)
}

// openDB opens the database as the running command's manifest entry says
// (guarantee G9): only a command that creates the database (sync) creates
// and migrates it; every other command opens an existing one without
// migrating it, read-only when it only reads.
func (a *app) openDB() (*store.DB, error) {
	if a.db != nil {
		return a.db, nil
	}
	spec, _ := contract.FindCommand(commandOf(append([]string{"spindle"}, a.argv...)))
	var db *store.DB
	var err error
	if spec.Effects.DB.Creates {
		db, err = store.Open(a.paths.DBFile())
	} else {
		db, err = store.OpenExisting(a.paths.DBFile(), spec.Effects.DB.Access != "write")
	}
	if err != nil {
		return nil, err
	}
	a.db = db
	return db, nil
}

// existingDB opens the database only if it exists, even for sync (which
// without a login backs up an existing database but creates none).
func (a *app) existingDB() (*store.DB, error) {
	if _, err := os.Stat(a.paths.DBFile()); errors.Is(err, fs.ErrNotExist) {
		return nil, store.ErrNoDatabase
	}
	return a.openDB()
}

func (a *app) auth(cfg config.Config) *spotify.Auth {
	return &spotify.Auth{ClientID: cfg.ClientID, AccountsURL: a.spotifyAccounts, HTTP: a.httpClient}
}

// spotifyClient returns an API client backed by the saved login.
func (a *app) spotifyClient() (*spotify.Client, error) {
	cfg, err := a.config()
	if err != nil {
		return nil, err
	}
	if cfg.ClientID == "" {
		return nil, spotify.ErrNoClientID
	}
	if _, err := spotify.LoadToken(a.paths.TokenFile()); err != nil {
		return nil, err
	}
	return &spotify.Client{
		BaseURL: a.spotifyAPI,
		HTTP:    a.httpClient,
		Tokens:  &spotify.TokenStore{Path: a.paths.TokenFile(), Auth: a.auth(cfg)},
		Sleep:   a.spotifySleep,
	}, nil
}

func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "linux":
		cmd = exec.Command("xdg-open", url)
	default:
		return errors.New("unsupported OS")
	}
	return cmd.Start()
}
