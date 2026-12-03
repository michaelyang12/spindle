package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

func (a *app) tagCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tag",
		Short: "Record vocabulary tags on tracks, artists, albums and playlists (append-only history)",
		Long: `Tags come from a fixed vocabulary (spindle vocab ls); aliases map to it.
Every add and remove is kept as a judgment with its reason; current tags are
in the current_tags view.

` + vocabHelp + `

` + subjectHelp,
	}
	cmd.AddCommand(a.tagChangeCmd("add"), a.tagChangeCmd("remove"), a.tagApplyCmd(), a.tagLsCmd())
	return cmd
}

func quoteAll(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = store.ShellQuote(s)
	}
	return strings.Join(q, " ")
}

func (a *app) tagChangeCmd(op string) *cobra.Command {
	var reason string
	use, short, example := "add", "Add tags to subjects", `  spindle tag add track:"Khruangbin - Maria También" warm mid dinner --reason "unhurried groove, soft vocals"
  spindle tag add artist:Bonobo artist:Tycho electronic --reason "downtempo electronic"
  spindle sql --raw "SELECT 'track:' || id FROM tracks WHERE ..." | spindle tag add - focus --reason "instrumental, steady"`
	var cmdAliases []string
	if op == "remove" {
		cmdAliases = []string{"remove"}
		use, short, example = "rm", "Remove tags from subjects", `  spindle tag rm spotify:track:6Ga9n1uOhK1T1F1oTeNFMw party --reason "too slow for a party"`
	}
	cmd := &cobra.Command{
		Use:     use + " <subject>... <tag>... --reason <why>",
		Aliases: cmdAliases,
		Short:   short,
		Long: short + ` in one transaction. Subjects come first (they contain ":"), then
tags. --reason is required: it is stored with each judgment. To give each
subject its own tags and reason, use spindle tag apply.

` + vocabHelp + `

` + subjectHelp,
		Example: example,
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			reason = strings.TrimSpace(reason)
			if reason == "" {
				return usageError(cmd, errors.New("--reason is required: say why, so the judgment can be reviewed later"))
			}
			subArgs, tagArgs := splitSubjects(args)
			switch {
			case len(subArgs) == 0:
				return usageError(cmd, fmt.Errorf("%q is not a subject: start with a URI, URL, <type>:<ref>, or - for stdin", args[0]))
			case len(tagArgs) == 0:
				return usageError(cmd, errors.New("no tags given after the subjects"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			// stdin is read before the transaction; a problem with it is
			// reported after unknown tags, as before.
			refs, where, refsErr := readSubjectRefs(cmd, subArgs)
			var aliases map[string]string
			// Tags and subjects resolve inside the write transaction, so a
			// concurrent vocab change cannot slip in between.
			changes, err := store.RecordTagOps(cmd.Context(), db, func(q store.Querier) ([]store.TagOp, error) {
				tags, err := store.LookupTags(cmd.Context(), q, tagArgs)
				if err != nil {
					return nil, err
				}
				if refsErr != nil {
					return nil, refsErr
				}
				subs, err := resolveSubjects(cmd, q, refs, where)
				if err != nil {
					return nil, err
				}
				aliases = tagAliases(tags)
				return store.TagOpsFor(subs, tags, op, reason)
			})
			if err != nil {
				return err
			}
			return a.printTagChanges(op, reason, aliases, changes)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why (required; stored with each judgment)")
	return cmd
}

func tagAliases(tags []store.ResolvedTag) map[string]string {
	out := map[string]string{}
	for _, t := range tags {
		if g := store.NormalizeTag(t.Given); g != t.Name {
			out[g] = t.Name
		}
	}
	return out
}

type tagLine struct {
	Subject string   `json:"subject"`
	Add     []string `json:"add"`
	Remove  []string `json:"remove"`
	Reason  string   `json:"reason"`
}

func (a *app) tagApplyCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "apply [file]",
		Short: "Apply per-subject tag changes from JSON lines, all or nothing",
		Long: `Reads one JSON object per line from the file, or stdin when the file is -
or omitted:

  {"subject": "track:Bonobo - Kerala", "add": ["dreamy", "mid"], "remove": ["party"], "reason": "hazy, steady"}

For each line, removals apply before additions. Every line is checked
first (subject, tags, reason, one energy level); if any line is bad, all
problems are reported with their line numbers and nothing is recorded.
Otherwise every change is recorded in one transaction.

` + vocabHelp,
		Example: `  spindle tag apply judgments.jsonl
  printf '%s\n' '{"subject":"artist:Tycho","add":["electronic","dreamy"],"reason":"lush downtempo"}' | spindle tag apply`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			in := cmd.InOrStdin()
			if len(args) == 1 && args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return withFix(err, "spindle tag apply <file of JSON lines>", "")
				}
				defer f.Close()
				in = f
			}
			lines, nums, err := readLines(in)
			if err != nil {
				return err
			}
			if len(lines) == 0 {
				return usageError(cmd, errors.New("no lines given"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			var aliases map[string]string
			// Lines are checked inside the write transaction, so a concurrent
			// vocab change either shows up as a problem or waits.
			changes, err := store.RecordTagOps(cmd.Context(), db, func(q store.Querier) ([]store.TagOp, error) {
				ops, al, err := checkTagLines(cmd, q, lines, nums)
				aliases = al
				return ops, err
			})
			if err != nil {
				return err
			}
			return a.printTagChanges("apply", "", aliases, changes)
		},
	}
}

// checkTagLines parses and resolves tag apply's lines through q, returning
// the ops and the aliases used, or a batch error listing every bad line.
func checkTagLines(cmd *cobra.Command, q store.Querier, lines []string, nums []int) ([]store.TagOp, map[string]string, error) {
	ctx := cmd.Context()
	var ops []store.TagOp
	var problems []problem
	aliases := map[string]string{}
	bad := func(n int, err error) {
		problems = append(problems, newProblem(contract.LineLocation("", n, ""), err))
	}
	for i, line := range lines {
		var tl tagLine
		dec := json.NewDecoder(strings.NewReader(line))
		dec.DisallowUnknownFields()
		err := dec.Decode(&tl)
		if err == nil && dec.More() {
			err = errors.New("more than one JSON value on the line")
		}
		if err != nil {
			bad(nums[i], fmt.Errorf("not a JSON object with subject, add, remove and reason: %v", err))
			continue
		}
		sub, err := parseSubject(cmd, q, tl.Subject)
		if err != nil {
			bad(nums[i], err)
			continue
		}
		op := store.TagOp{Subject: sub, Reason: tl.Reason}
		if op.Add, err = store.LookupTags(ctx, q, tl.Add); err != nil {
			bad(nums[i], err)
			continue
		}
		if op.Remove, err = store.LookupTags(ctx, q, tl.Remove); err != nil {
			bad(nums[i], err)
			continue
		}
		if err := store.CheckTagOp(op); err != nil {
			bad(nums[i], err)
			continue
		}
		for k, v := range tagAliases(append(slices.Clone(op.Add), op.Remove...)) {
			aliases[k] = v
		}
		ops = append(ops, op)
	}
	if len(problems) > 0 {
		return nil, nil, &batchError{msg: fmt.Sprintf("%d of %d lines have problems; nothing was recorded", len(problems), len(lines)),
			problems: problems, fix: "spindle tag apply --help", note: "fix those lines and rerun; subjects resolve as in spindle show, tags as in spindle vocab ls"}
	}
	return ops, aliases, nil
}

// printTagChanges reports tag add, rm or apply: an alias line per alias, a
// summary, and (in tables) at most defaultLimit subjects.
func (a *app) printTagChanges(op, reason string, aliases map[string]string, changes []store.TagChange) error {
	judgments, unchanged := 0, 0
	for _, c := range changes {
		judgments += len(c.Added) + len(c.Removed) + len(c.Replaced)
		unchanged += len(c.Unchanged)
	}
	const hint = "Pass --json to see every subject."
	if a.jsonOut {
		return a.writeJSON(struct {
			Op             string            `json:"op"`
			Reason         string            `json:"reason,omitempty"`
			Aliases        map[string]string `json:"aliases"`
			JudgmentsAdded int               `json:"judgments_added"`
			store.List[store.TagChange]
		}{op, reason, aliases, judgments, store.NewList(changes, len(changes), "")})
	}
	for _, given := range slices.Sorted(maps.Keys(aliases)) {
		fmt.Fprintf(a.stdout, "%s is an alias of %s\n", given, aliases[given])
	}
	fmt.Fprintf(a.stdout, "Recorded %d judgments on %d subjects (%d tags already as asked).\n", judgments, len(changes), unchanged)
	shown := changes
	if len(shown) > defaultLimit {
		shown = shown[:defaultLimit]
	}
	rows := make([][]string, len(shown))
	for i, c := range shown {
		row := []string{c.Subject.Type, c.Subject.ID, c.Subject.Name}
		switch op {
		case "add":
			row = append(row, strings.Join(c.Added, ", "), strings.Join(c.Unchanged, ", "), strings.Join(c.Replaced, ", "))
		case "remove":
			row = append(row, strings.Join(c.Removed, ", "), strings.Join(c.Unchanged, ", "))
		default:
			row = append(row, strings.Join(c.Added, ", "), strings.Join(c.Removed, ", "), strings.Join(c.Unchanged, ", "), strings.Join(c.Replaced, ", "))
		}
		rows[i] = row
	}
	cols := map[string][]string{
		"add":    {"TYPE", "ID", "NAME", "ADDED", "ALREADY_TAGGED", "REPLACED"},
		"remove": {"TYPE", "ID", "NAME", "REMOVED", "NOT_TAGGED"},
		"apply":  {"TYPE", "ID", "NAME", "ADDED", "REMOVED", "UNCHANGED", "REPLACED"},
	}[op]
	a.printRows(cols, rows, len(changes), hint)
	return nil
}

// parseEnergy reads --energy: a level ("high") or a range of levels
// ("mid..peak", "high..", "..mid") into rank bounds.
func parseEnergy(cmd *cobra.Command, db *store.DB, s string) (lo, hi *int, err error) {
	if s == "" {
		return nil, nil, nil
	}
	from, to, isRange := strings.Cut(s, "..")
	if !isRange {
		to = from
	}
	vocab, err := store.ListVocab(cmd.Context(), db, "energy", false)
	if err != nil {
		return nil, nil, err
	}
	rank := func(name string) (*int, error) {
		if strings.TrimSpace(name) == "" {
			return nil, nil
		}
		tags, err := store.LookupTags(cmd.Context(), db, []string{name})
		if err != nil {
			return nil, err
		}
		for _, v := range vocab {
			if v.Name == tags[0].Name {
				return v.Rank, nil
			}
		}
		return nil, usageError(cmd, fmt.Errorf("--energy takes energy levels; %q is a %s tag", tags[0].Name, tags[0].Kind))
	}
	if lo, err = rank(from); err != nil {
		return nil, nil, err
	}
	if hi, err = rank(to); err != nil {
		return nil, nil, err
	}
	if lo == nil && hi == nil {
		return nil, nil, usageError(cmd, errors.New(`--energy needs a level or a range such as mid..peak`))
	}
	if lo != nil && hi != nil && *lo > *hi {
		lo, hi = hi, lo
	}
	return lo, hi, nil
}

func tagNames(tags []store.ResolvedTag) []string {
	out := make([]string, len(tags))
	for i, t := range tags {
		out[i] = t.Name
	}
	return out
}

func (a *app) tagLsCmd() *cobra.Command {
	var types, anyOf, noneOf []string
	var energy, sortBy string
	var limit int
	cmd := &cobra.Command{
		Use:   "ls [tags...]",
		Short: "List subjects by their current tags (all of the given tags, plus --any, --not, --energy)",
		Long: `Lists subjects that carry every tag given, at least one --any tag, no --not
tag, and an energy level within --energy. With no tags, lists every tagged
subject. Tags are not inherited: an artist tagged funk does not make its
tracks funk; for that, join current_tags with track_artists in spindle sql.
--sort affinity puts tracks with the highest affinity (plays and likes,
see spindle schema track_affinity) first.`,
		Example: `  spindle tag ls focus --type track
  spindle tag ls workout --energy high..peak --not sleep --sort affinity --json
  spindle tag ls --any dinner --any "late night" --type track,album`,
		RunE: func(cmd *cobra.Command, args []string) error {
			for _, t := range types {
				if !slices.Contains(store.SubjectTypes, t) {
					return usageError(cmd, fmt.Errorf("unknown type %q (types: %s)", t, strings.Join(store.SubjectTypes, ", ")))
				}
			}
			if sortBy != "recent" && sortBy != "affinity" {
				return usageError(cmd, errors.New("--sort is recent or affinity"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			q := store.TagQuery{Types: types, Sort: sortBy}
			for _, x := range []struct {
				names []string
				dst   *[]string
			}{{args, &q.All}, {anyOf, &q.Any}, {noneOf, &q.Not}} {
				tags, err := store.LookupTags(ctx, db, x.names)
				if err != nil {
					return err
				}
				*x.dst = tagNames(tags)
			}
			if q.MinRank, q.MaxRank, err = parseEnergy(cmd, db, energy); err != nil {
				return err
			}
			const hint = "Add tags, --type or --not to narrow, or pass --limit N (0 for all)."
			res, err := store.TaggedWith(ctx, db, q, limit, hint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			rows := make([][]string, len(res.Items))
			for i, s := range res.Items {
				aff := ""
				if s.Affinity != nil {
					aff = strconv.FormatFloat(*s.Affinity, 'f', 2, 64)
				}
				rows[i] = []string{s.Type, s.ID, s.Name, strings.Join(s.Tags, ", "), aff}
			}
			a.printRows([]string{"TYPE", "ID", "NAME", "TAGS", "AFFINITY"}, rows, res.Total, hint)
			return nil
		},
	}
	cmd.Flags().StringSliceVar(&types, "type", nil, "only these subject types, comma-separated ("+strings.Join(store.SubjectTypes, ", ")+")")
	cmd.Flags().StringSliceVar(&anyOf, "any", nil, "require at least one of these tags (comma-separated or repeated)")
	cmd.Flags().StringSliceVar(&noneOf, "not", nil, "exclude subjects with any of these tags (comma-separated or repeated)")
	cmd.Flags().StringVar(&energy, "energy", "", "energy level or range, such as high or mid..peak")
	cmd.Flags().StringVar(&sortBy, "sort", "recent", "recent (latest tagging first) or affinity (tracks you play and like most first)")
	addLimitFlag(cmd, &limit)
	return cmd
}
