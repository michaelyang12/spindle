package cli

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/config"
)

// selectAccount picks the account the command works on, once flags are
// parsed: --account, then SPINDLE_ACCOUNT, then the saved account, then
// default. A --quiet sync or tick (the scheduled job's command) skips the
// saved account, so a job installed before accounts existed, which names
// none, keeps syncing the default account after spindle account use.
func (a *app) selectAccount(cmd *cobra.Command) error {
	quiet := false
	if f := cmd.Flags().Lookup("quiet"); f != nil && f.Changed {
		quiet = true
	}
	env := os.Getenv(config.AccountEnv)
	sel, err := config.SelectAccount(a.base, a.accountFlag, cmd.Flags().Changed("account"), env, !quiet)
	if err != nil {
		note := ""
		if !cmd.Flags().Changed("account") && strings.TrimSpace(env) != "" {
			note = config.AccountEnv + " is set to " + shellQuote(env)
		}
		return &cliError{err: err, fix: "spindle account ls", note: note, code: exitUsage}
	}
	a.account = sel
	a.paths = a.base.Account(sel.Name)
	// Say which account is in use when nothing on the command line says so,
	// so a saved or inherited choice cannot go unnoticed at a terminal.
	inAccountCmd := cmd.HasParent() && cmd.Parent().Name() == "account"
	if sel.Name != config.DefaultAccount && sel.Source != config.FromFlag && !quiet && !a.jsonOut && !inAccountCmd && isTerminal(a.stderr) {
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
	}
	return "nothing chose another"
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
