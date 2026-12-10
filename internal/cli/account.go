package cli

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
	"github.com/michaelyang12/spindle/internal/store"
)

// accountOptional marks commands that work without an account chosen
// (spindle account ..., config set): with several accounts and nothing
// choosing one, they still run, with a.account empty.
const accountOptional = "account-optional"

// accountCreates marks commands that create the account they name (auth
// login).
const accountCreates = "account-creates"

// prepare runs before every command once flags are parsed: it moves the
// layout of spindle before accounts, then picks the account.
func (a *app) prepare(cmd *cobra.Command) error {
	if cmd.Name() == "help" || cmd.Name() == "completion" || (cmd.HasParent() && cmd.Parent().Name() == "completion") {
		return nil
	}
	quiet := false
	if f := cmd.Flags().Lookup("quiet"); f != nil && f.Changed {
		quiet = true
		a.logStamp = time.Now().Format(time.RFC3339) + " "
	}
	if err := a.migrateLayout(cmd.Context(), quiet); err != nil {
		return err
	}
	return a.selectAccount(cmd, quiet)
}

// selectAccount picks the account the command works on: --account, then
// SPINDLE_ACCOUNT, then the account spindle account use saved (for a quiet
// sync or tick, the scheduled job's command, the account of jobs that name
// none instead), then the only account, or default when there is none.
func (a *app) selectAccount(cmd *cobra.Command, quiet bool) error {
	env := os.Getenv(config.AccountEnv)
	sel, err := config.SelectAccount(a.base, a.accountFlag, cmd.Flags().Changed("account"), env, quiet)
	if amb, ok := errors.AsType[*config.AmbiguousAccountError](err); ok {
		if cmd.Annotations[accountOptional] != "" {
			return nil
		}
		cands := make([]store.Candidate, len(amb.Names))
		for i, n := range amb.Names {
			cands[i] = store.Candidate{ID: n, Label: "spindle account use " + n}
		}
		return &cliError{err: err, fix: "spindle account use <name>", candidates: cands, code: exitNotFound,
			note: "pass --account <name>, or save the account commands use (ask whose library this is)"}
	}
	if err != nil {
		note := ""
		if !cmd.Flags().Changed("account") && strings.TrimSpace(env) != "" {
			note = config.AccountEnv + " is set to " + shellQuote(env)
		}
		return &cliError{err: err, fix: "spindle account ls", note: note, code: exitUsage}
	}
	// A named account must exist, except for commands that create one: a
	// mistyped name would otherwise leave a folder behind (sync takes its
	// lock there), and with it a second account.
	if sel.Source != config.FromFallback && sel.Source != config.FromOnly && cmd.Annotations[accountOptional] == "" &&
		cmd.Annotations[accountCreates] == "" && !config.AccountExists(a.base, sel.Name) {
		names, _ := config.ListAccounts(a.base)
		cands := make([]store.Candidate, len(names))
		for i, n := range names {
			cands[i] = store.Candidate{ID: n, Label: "--account " + n}
		}
		return &cliError{err: fmt.Errorf("no account %s (%s)", sel.Name, sourceText(sel.Source)), fix: "spindle account ls", candidates: cands,
			note: "spindle auth login --account " + sel.Name + " creates it", code: exitNotFound}
	}
	a.account = sel
	a.paths = a.base.Account(sel.Name)
	// Say which account is in use when the command line does not, so a
	// saved or inherited choice cannot go unnoticed at a terminal.
	inAccountCmd := cmd.HasParent() && cmd.Parent().Name() == "account"
	if (sel.Source == config.FromSaved || sel.Source == config.FromEnv) && !quiet && !a.jsonOut && !inAccountCmd && isTerminal(a.stderr) {
		fmt.Fprintln(a.stderr, a.errColor.dim("account: "+sel.Name+" ("+sourceText(sel.Source)+")"))
	}
	return nil
}

// sourceText says why an account is the one in use.
func sourceText(source string) string {
	switch source {
	case config.FromFlag:
		return "--account"
	case config.FromEnv:
		return config.AccountEnv
	case config.FromSaved:
		return "spindle account use"
	case config.FromSchedule:
		return "scheduled job naming no account"
	case config.FromOnly:
		return "the only account"
	}
	return "no account yet"
}

// withAccount adds --account to a spindle fix when something chose the
// account, so running the fix reaches the same account: agents' shells do
// not keep SPINDLE_ACCOUNT, and the saved account may change.
func (a *app) withAccount(fix string) string {
	if !a.account.Explicit() || !strings.HasPrefix(fix, "spindle ") || strings.Contains(fix, "--account") {
		return fix
	}
	for _, sep := range []string{"|", "&&", ";", "\n"} {
		if strings.Contains(fix, sep) {
			return fix
		}
	}
	return fix + " --account " + a.account.Name
}

// optional marks cmd as working without an account chosen.
func optional(cmd *cobra.Command) *cobra.Command {
	if cmd.Annotations == nil {
		cmd.Annotations = map[string]string{}
	}
	cmd.Annotations[accountOptional] = "yes"
	return cmd
}
