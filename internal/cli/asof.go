package cli

import (
	"fmt"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// evalTime is the evaluation time (guarantee G2): --as-of, or now. Times
// spindle records stay wall-clock (a.clock).
func (a *app) evalTime() time.Time {
	if a.asOf != nil {
		return *a.asOf
	}
	return a.clock()
}

// asOfValue is the --as-of flag.
type asOfValue struct{ a *app }

func (v asOfValue) String() string {
	if v.a.asOf == nil {
		return ""
	}
	return contract.Time(*v.a.asOf)
}

func (v asOfValue) Type() string { return "timestamp" }

func (v asOfValue) Set(s string) error {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return fmt.Errorf("--as-of takes an RFC 3339 timestamp such as 2026-12-01T00:00:00Z, not %q", s)
	}
	t = t.UTC().Truncate(time.Millisecond)
	v.a.asOf = &t
	store.SetAsOf(t)
	return nil
}

// addAsOfFlags gives --as-of to every command that opens the database.
func (a *app) addAsOfFlags(cmd *cobra.Command) {
	for _, sub := range cmd.Commands() {
		a.addAsOfFlags(sub)
	}
	if !cmd.Runnable() || !cmd.HasParent() {
		return
	}
	spec, ok := contract.FindCommand(strings.TrimPrefix(cmd.CommandPath(), "spindle "))
	if !ok || spec.Effects.DB.Access != "read" && spec.Effects.DB.Access != "write" {
		return
	}
	cmd.Flags().Var(asOfValue{a}, "as-of", "evaluate time-dependent results (affinity decay, windows, stale and due times) at this RFC 3339 time instead of now")
}
