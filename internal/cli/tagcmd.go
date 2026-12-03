package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
  spindle sql --raw "SELECT json_quote('track:' || id) FROM tracks WHERE ..." | spindle tag add - focus --reason "instrumental, steady"`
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
			inputs, err := readSubjectInputs(cmd, subArgs)
			if err != nil {
				return err
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			command := "tag add"
			if op == "remove" {
				command = "tag rm"
			}
			// Tags and subjects resolve inside the write transaction, so a
			// concurrent vocab change cannot slip in between.
			var reqs []tagRequest
			w, err := store.RecordTagOps(cmd.Context(), db, func(q store.Querier) ([]store.TagOp, error) {
				tags, locs, err := lookupTagArgs(cmd, q, tagArgs, len(subArgs))
				if err != nil {
					return nil, err
				}
				subs, err := resolveSubjects(cmd, q, inputs)
				if err != nil {
					return nil, err
				}
				reqs = make([]tagRequest, len(subs))
				ops := make([]store.TagOp, len(subs))
				for i, sub := range subs {
					o := store.TagOp{Subject: sub.subject, Reason: reason}
					if op == "add" {
						o.Add = tags
					} else {
						o.Remove = tags
					}
					ops[i] = o
					reqs[i] = tagRequest{subject: sub, op: o, tagLocs: map[string][]*contract.Location{op: locs}}
				}
				return ops, nil
			})
			if err != nil {
				return err
			}
			return a.reportTagWrite(cmd, db, command, reqs, w)
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why (required; stored with each judgment)")
	return cmd
}

// lookupTagArgs resolves the tag arguments (from argument index first on)
// through q, once per distinct tag, with the location of each.
func lookupTagArgs(cmd *cobra.Command, q store.Querier, names []string, first int) ([]store.ResolvedTag, []*contract.Location, error) {
	var tags []store.ResolvedTag
	var locs []*contract.Location
	var problems []problem
	for j, name := range names {
		loc := contract.ArgLocation(first + j)
		found, err := store.LookupTags(cmd.Context(), q, []string{name})
		if err != nil {
			problems = append(problems, newProblem(loc, err))
			continue
		}
		if !slices.ContainsFunc(tags, func(t store.ResolvedTag) bool { return t.Name == found[0].Name }) {
			tags, locs = append(tags, found[0]), append(locs, loc)
		}
	}
	switch {
	case len(problems) == 1:
		return nil, nil, problems[0].err
	case len(problems) > 1:
		return nil, nil, &batchError{msg: fmt.Sprintf("%d of %d tags are not in the vocabulary; nothing was recorded", len(problems), len(names)),
			problems: problems, fix: "spindle vocab ls", note: "use vocabulary tags or their aliases"}
	}
	return tags, locs, nil
}

// reportTagWrite writes urn:spindle:tag.write:2, or the table.
func (a *app) reportTagWrite(cmd *cobra.Command, db *store.DB, command string, reqs []tagRequest, w store.TagWrite) error {
	data, err := tagWriteResult(cmd, db, command, reqs, w)
	if err != nil {
		return err
	}
	if a.jsonOut {
		return a.writeDoc("tag.write", data, nil)
	}
	a.printTagWrite(data)
	return nil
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
			r, path := cmd.InOrStdin(), ""
			if len(args) == 1 && args[0] != "-" {
				f, err := os.Open(args[0])
				if err != nil {
					return withFix(err, "spindle tag apply <file of JSON lines>", "")
				}
				defer f.Close()
				if path, err = filepath.Abs(args[0]); err != nil {
					return err
				}
				r = f
			}
			in, err := readJSONLines(r, path)
			if err != nil {
				return err
			}
			specs := parseTagLines(in)
			if len(in.probs) > 0 {
				return tagLineError(in.probs, len(in.lines))
			}
			if len(specs) == 0 {
				return usageError(cmd, errors.New("no lines given"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			// Lines resolve inside the write transaction, so a concurrent
			// vocab change either shows up as a problem or waits.
			var reqs []tagRequest
			w, err := store.RecordTagOps(cmd.Context(), db, func(q store.Querier) ([]store.TagOp, error) {
				reqs, err = resolveTagLines(cmd, q, in, specs)
				if err != nil {
					return nil, err
				}
				ops := make([]store.TagOp, len(reqs))
				for i, r := range reqs {
					ops[i] = r.op
				}
				return ops, nil
			})
			if err != nil {
				return err
			}
			return a.reportTagWrite(cmd, db, "tag apply", reqs, w)
		},
	}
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
	var limit, offset int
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
			if err := checkPage(cmd, limit, offset); err != nil {
				return err
			}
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
			const hint = "Add tags, --type or --not to narrow, or pass --limit N (0 for all) or --offset N."
			res, err := store.TaggedWith(ctx, db, q, limit, offset)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("tag.ls", res, nil)
			}
			rows := make([][]string, len(res.Items))
			for i, s := range res.Items {
				aff := ""
				if s.Affinity != nil {
					aff = strconv.FormatFloat(s.Affinity.Score, 'f', 2, 64)
				}
				tags := make([]string, len(s.Tags))
				for j, t := range s.Tags {
					tags[j] = t.Tag
				}
				rows[i] = []string{s.Type, s.ID, s.Name, strings.Join(tags, ", "), aff}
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
	addPageFlags(cmd, &limit, &offset, defaultLimit)
	return cmd
}
