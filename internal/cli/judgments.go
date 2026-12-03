package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const subjectHelp = `A subject is a Spotify URI or URL, or <type>:<ref> where type is track,
artist, album or playlist and ref is an ID or a name as for spindle show
(for tracks and albums, "artist - title"). Pass - to read subjects from
stdin, one per line (blank lines and lines starting with # are skipped),
for example from spindle sql --raw "SELECT 'track:' || id FROM ...".`

const vocabHelp = `Kinds: mood is the feeling (warm, dark), energy the intensity on one
scale (low < mid < high < peak; one per subject, so adding one replaces the
last), context when to play it (focus, dinner), genre a broad bucket (spindle
profile and top tags count genres from these). Tags are not inherited: an artist's tag
does not apply to its tracks. "-" and "_" read as spaces (late-night is late
night); quote multi-word tags and r&b in the shell.`

// spotifyRef extracts the type and ID from a Spotify URI or open.spotify.com
// URL.
func spotifyRef(s string) (kind, id string, ok bool) {
	if k, id, ok := spotify.ParseURI(s); ok {
		return k, id, true
	}
	u, err := url.Parse(s)
	if err != nil || !strings.HasSuffix(u.Host, "spotify.com") {
		return "", "", false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) > 0 && strings.HasPrefix(parts[0], "intl-") {
		parts = parts[1:]
	}
	if len(parts) < 2 || parts[1] == "" {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// parseSubject turns a subject argument into a library item.
func parseSubject(cmd *cobra.Command, q store.Querier, s string) (store.Subject, error) {
	s = strings.TrimSpace(s)
	typ, ref := "", s
	if t, r, ok := strings.Cut(s, ":"); ok && slices.Contains(store.SubjectTypes, t) {
		typ, ref = t, strings.TrimSpace(r)
	}
	if kind, id, ok := spotifyRef(ref); ok {
		switch {
		case !slices.Contains(store.SubjectTypes, kind):
			return store.Subject{}, usageError(cmd, fmt.Errorf("%q is a %s; only a %s can be judged", s, kind, strings.Join(store.SubjectTypes, ", ")))
		case typ != "" && kind != typ:
			return store.Subject{}, usageError(cmd, fmt.Errorf("%q is a %s, not a %s", s, kind, typ))
		}
		return store.ResolveSubject(cmd.Context(), q, kind, "spotify:"+kind+":"+id)
	}
	if typ == "" || ref == "" {
		return store.Subject{}, usageError(cmd, fmt.Errorf("subject %q is not a Spotify URI or URL, or <type>:<ref> such as track:\"Khruangbin - Maria También\"", s))
	}
	return store.ResolveSubject(cmd.Context(), q, typ, ref)
}

// readLines returns stdin's non-blank lines that are not # comments, with
// their line numbers.
func readLines(r io.Reader) ([]string, []int, error) {
	var lines []string
	var nums []int
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for n := 1; sc.Scan(); n++ {
		if line := strings.TrimSpace(sc.Text()); line != "" && !strings.HasPrefix(line, "#") {
			lines, nums = append(lines, line), append(nums, n)
		}
	}
	return lines, nums, sc.Err()
}

// readSubjectRefs gathers subject arguments, reading stdin's lines for "-",
// with where each came from (argument n, stdin line n). It runs before the
// write transaction, so the lock is never held while stdin is read.
func readSubjectRefs(cmd *cobra.Command, args []string) (refs, where []string, err error) {
	if stdins := len(slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s != "-" })); stdins > 1 {
		return nil, nil, usageError(cmd, errors.New("- (stdin) may be given once"))
	}
	for i, arg := range args {
		if arg != "-" {
			refs, where = append(refs, arg), append(where, "argument "+strconv.Itoa(i+1))
			continue
		}
		lines, nums, err := readLines(cmd.InOrStdin())
		if err != nil {
			return nil, nil, err
		}
		if len(lines) == 0 {
			return nil, nil, usageError(cmd, errors.New("no subjects given (stdin was empty)"))
		}
		for j, l := range lines {
			refs, where = append(refs, l), append(where, "stdin line "+strconv.Itoa(nums[j]))
		}
	}
	return refs, where, nil
}

// resolveSubjects resolves subject refs from readSubjectRefs through q
// (the write transaction, so what is resolved is what gets written). retry
// builds the command to rerun with a subject substituted, for the fix of an
// ambiguous name. Every bad subject is reported, with its stdin line.
func resolveSubjects(cmd *cobra.Command, q store.Querier, refs, where []string, retry func(subject string) string) ([]store.Subject, error) {
	var out []store.Subject
	var problems []problem
	var first error
	code := exitNotFound
	for i, r := range refs {
		s, err := parseSubject(cmd, q, r)
		if err != nil {
			// Only a single subject gets a full command to rerun: in a
			// batch it would cover that subject alone.
			if len(refs) == 1 {
				err = subjectError(err, retry)
			}
			if first == nil {
				first = err
			}
			if ce := (*cliError)(nil); errors.As(err, &ce) && ce.code == exitUsage {
				code = exitUsage
			}
			problems = append(problems, newProblem(where[i], err))
			continue
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	switch {
	case len(problems) == 0:
		return out, nil
	case len(refs) == 1:
		return nil, first
	}
	return nil, &batchError{msg: fmt.Sprintf("%d of %d subjects could not be used; nothing was recorded", len(problems), len(refs)),
		problems: problems, fix: "spindle find <name>", note: "fix or drop those subjects, then rerun", code: code}
}

// subjectError gives an ambiguous name the command to rerun with one of the
// candidates.
func subjectError(err error, retry func(string) string) error {
	var amb *store.AmbiguousError
	if errors.As(err, &amb) {
		return &cliError{err: err, fix: retry(amb.Kind + ":<one of the candidate IDs>"), code: exitNotFound}
	}
	return err
}

// splitSubjects splits arguments into the leading subjects (anything with a
// ":", or - for stdin) and the tags after them. Tags never contain ":".
func splitSubjects(args []string) (subs, tags []string) {
	i := 0
	for i < len(args) && (args[i] == "-" || strings.Contains(args[i], ":")) {
		i++
	}
	return args[:i], args[i:]
}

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
			retry := func(subject string) string {
				return fmt.Sprintf("%s %s %s --reason %s", cmd.CommandPath(), subject, quoteAll(tagArgs), store.ShellQuote(reason))
			}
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
				subs, err := resolveSubjects(cmd, q, refs, where, retry)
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
	notFound := true
	bad := func(n int, err error) {
		var nf *store.NotFoundError
		var amb *store.AmbiguousError
		var ut *store.UnknownTagError
		if !errors.As(err, &nf) && !errors.As(err, &amb) && !errors.As(err, &ut) {
			notFound = false
		}
		problems = append(problems, newProblem("line "+strconv.Itoa(n), err))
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
		code := exitUsage
		if notFound {
			code = exitNotFound
		}
		return nil, nil, &batchError{msg: fmt.Sprintf("%d of %d lines have problems; nothing was recorded", len(problems), len(lines)),
			problems: problems, fix: "spindle tag apply --help", note: "fix those lines and rerun; subjects resolve as in spindle show, tags as in spindle vocab ls", code: code}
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

func (a *app) noteCmd() *cobra.Command {
	return &cobra.Command{
		Use:   `note <subject>... "<text>"`,
		Short: "Record a free-text note about tracks, artists, albums or playlists (append-only)",
		Long:  "Notes are kept as judgments, newest shown first by spindle show. The text\ncomes last; the same note goes on every subject given (- reads subjects\nfrom stdin), in one transaction.\n\n" + subjectHelp,
		Example: `  spindle note artist:Khruangbin "Best as a late-night backdrop; avoid mixing with vocal-heavy tracks"
  spindle note artist:Bonobo artist:Tycho "Good openers for a focus session"`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			text := args[len(args)-1]
			if strings.TrimSpace(text) == "" {
				return usageError(cmd, errors.New("the note is empty"))
			}
			if subArgs, rest := splitSubjects(args[:len(args)-1]); len(rest) > 0 {
				return usageError(cmd, fmt.Errorf("%q is not a subject; the note text comes last, in quotes", rest[0]))
			} else if len(subArgs) == 0 {
				return usageError(cmd, errors.New("no subject given"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			retry := func(subject string) string {
				return fmt.Sprintf("spindle note %s %s", subject, store.ShellQuote(text))
			}
			refs, where, err := readSubjectRefs(cmd, args[:len(args)-1])
			if err != nil {
				return err
			}
			subs, ids, err := store.AddNotes(cmd.Context(), db, text, func(q store.Querier) ([]store.Subject, error) {
				return resolveSubjects(cmd, q, refs, where, retry)
			})
			if err != nil {
				return err
			}
			if a.jsonOut {
				type noted struct {
					Subject    store.Subject `json:"subject"`
					JudgmentID int64         `json:"judgment_id"`
				}
				items := make([]noted, len(subs))
				for i, s := range subs {
					items[i] = noted{s, ids[i]}
				}
				return a.writeJSON(store.NewList(items, len(items), ""))
			}
			for _, s := range subs {
				fmt.Fprintf(a.stdout, "Noted on %s %s (%s).\n", s.Type, s.Name, s.ID)
			}
			return nil
		},
	}
}

func (a *app) vocabCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "vocab",
		Short: "List and maintain the tag vocabulary (moods, energy levels, contexts, genres) and its aliases",
		Long:  vocabHelp,
	}
	var kind string
	var retired bool
	ls := &cobra.Command{
		Use:   "ls",
		Short: "List vocabulary tags with their aliases and how many subjects carry them",
		Long: `Lists live tags by kind with their aliases, the old names of tags renamed
into them ("was: ..."), and how many subjects carry each. --retired also
lists renamed and dropped tags; vocab add revives a retired name.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if kind != "" && !slices.Contains(store.TagKinds, kind) {
				return usageError(cmd, fmt.Errorf("unknown kind %q (kinds: %s)", kind, strings.Join(store.TagKinds, ", ")))
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			vocab, err := store.ListVocab(cmd.Context(), db, kind, retired)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(store.NewList(vocab, len(vocab), ""))
			}
			rows := make([][]string, len(vocab))
			for i, v := range vocab {
				rank := ""
				if v.Rank != nil {
					rank = strconv.Itoa(*v.Rank)
				}
				aliases := slices.Clone(v.Aliases)
				for _, r := range v.Replaces {
					aliases = append(aliases, "was: "+r)
				}
				name := v.Name
				switch {
				case v.ReplacedBy != "":
					name += " (retired, now " + v.ReplacedBy + ")"
				case v.RetiredAt != "":
					name += " (retired)"
				}
				rows[i] = []string{v.Kind, name, rank, strconv.Itoa(v.Uses), strings.Join(aliases, ", "), v.Description}
			}
			a.printTable([]string{"KIND", "TAG", "RANK", "USES", "ALIASES", "DESCRIPTION"}, rows)
			return nil
		},
	}
	ls.Flags().StringVar(&kind, "kind", "", "only this kind ("+strings.Join(store.TagKinds, ", ")+")")
	ls.Flags().BoolVar(&retired, "retired", false, "also list renamed and dropped tags")

	var addKind, description string
	var rank int
	add := &cobra.Command{
		Use:   "add <tag> --kind <kind>",
		Short: "Add a tag to the vocabulary",
		Long: `Adds a tag of kind mood, energy, context or genre. Energy tags need --rank
to place them on the scale (low 10, mid 20, high 30, peak 40). Prefer an
alias (spindle vocab alias) when the word means the same as an existing tag,
and add tags only when the user agrees the vocabulary needs them. Names use
letters, digits, spaces, & and '. Adding a retired tag's name revives it
(same kind only).`,
		Example: `  spindle vocab add bittersweet --kind mood --description "happy and sad at once"
  spindle vocab add simmering --kind energy --rank 25`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var r *int
			if cmd.Flags().Changed("rank") {
				r = &rank
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			v, err := store.AddVocab(cmd.Context(), db, args[0], addKind, r, description)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(v)
			}
			fmt.Fprintf(a.stdout, "Added %s tag %q.\n", v.Kind, v.Name)
			return nil
		},
	}
	add.Flags().StringVar(&addKind, "kind", "", "mood, energy, context or genre (required)")
	add.Flags().IntVar(&rank, "rank", 0, "position on the energy scale (energy tags only)")
	add.Flags().StringVar(&description, "description", "", "what the tag means")

	alias := &cobra.Command{
		Use:     "alias <alias> <tag>",
		Short:   "Make another word resolve to a vocabulary tag",
		Example: `  spindle vocab alias groovy funk`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.openDB()
			if err != nil {
				return err
			}
			tag, err := store.AddAlias(cmd.Context(), db, args[0], args[1])
			if err != nil {
				return err
			}
			al := store.NormalizeTag(args[0])
			if a.jsonOut {
				return a.writeJSON(map[string]string{"alias": al, "tag": tag})
			}
			fmt.Fprintf(a.stdout, "%q now means %q.\n", al, tag)
			return nil
		},
	}
	unalias := &cobra.Command{
		Use:   "unalias <alias>",
		Short: "Remove an alias (judgments never store aliases, so nothing else changes)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.openDB()
			if err != nil {
				return err
			}
			tag, err := store.RemoveAlias(cmd.Context(), db, args[0])
			if err != nil {
				return err
			}
			al := store.NormalizeTag(args[0])
			if a.jsonOut {
				return a.writeJSON(map[string]string{"removed_alias": al, "tag": tag})
			}
			fmt.Fprintf(a.stdout, "%q no longer means %q.\n", al, tag)
			return nil
		},
	}

	var reason string
	printChange := func(ch store.VocabChange) error {
		if a.jsonOut {
			return a.writeJSON(ch)
		}
		switch ch.Action {
		case "renamed", "merged":
			fmt.Fprintf(a.stdout, "%s %q into %q; re-tagged %d subjects.\n", strings.ToUpper(ch.Action[:1])+ch.Action[1:], ch.Tag, ch.Into, ch.Subjects)
			if ch.OldName == "alias" {
				fmt.Fprintf(a.stdout, "%q is now an alias of %q (spindle vocab unalias %s frees the name).\n", ch.Tag, ch.Into, store.ShellQuote(ch.Tag))
			} else {
				fmt.Fprintf(a.stdout, "%q stays retired for its judgments and resolves to %q.\n", ch.Tag, ch.Into)
			}
		case "deleted":
			fmt.Fprintf(a.stdout, "Deleted %q (it was never used).\n", ch.Tag)
		default:
			fmt.Fprintf(a.stdout, "Retired %q; removed it from %d subjects. Its history stays in spindle export.\n", ch.Tag, ch.Subjects)
		}
		return nil
	}
	rename := &cobra.Command{
		Use:   "rename <tag> <new-name> --reason <why>",
		Short: "Rename a tag, or merge it into an existing tag of the same kind",
		Long: `Subjects carrying the tag get a remove and an add judgment (with the
reason), its aliases move to the new name, and the old name keeps resolving
to the new one: as an alias if the tag was never used (vocab unalias frees
it), otherwise as a retired tag kept for its judgments (vocab add revives
it). Renaming a tag to one of its aliases swaps them; renaming to a retired
tag of the same kind revives it.`,
		Example: `  spindle vocab rename "late night" "after hours" --reason "clearer"
  spindle vocab rename euphoric playful --reason "merge: too close to tell apart"`,
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(reason) == "" {
				return usageError(cmd, errors.New("--reason is required"))
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			ch, err := store.RenameTag(cmd.Context(), db, args[0], args[1], reason)
			if err != nil {
				return err
			}
			return printChange(ch)
		},
	}
	rename.Flags().StringVar(&reason, "reason", "", "why (required; stored on re-tagging judgments)")
	var rmReason string
	rm := &cobra.Command{
		Use:   "rm <tag> --reason <why>",
		Short: "Drop a tag: deleted if never used, otherwise removed from its subjects and retired",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(rmReason) == "" {
				return usageError(cmd, errors.New("--reason is required"))
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			ch, err := store.RetireTag(cmd.Context(), db, args[0], rmReason)
			if err != nil {
				return err
			}
			return printChange(ch)
		},
	}
	rm.Flags().StringVar(&rmReason, "reason", "", "why (required; stored on removal judgments)")
	cmd.AddCommand(ls, add, alias, unalias, rename, rm)
	return cmd
}

func (a *app) exportCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the tag vocabulary and the full judgment history as YAML (JSON with --json)",
		Long: `Exports every vocabulary tag (retired ones included) with its aliases and
every judgment (tag adds, removes and notes, oldest first) with its
subject's name, for review or backup. Writes YAML to stdout (JSON with
--json), or to --output, whose extension picks the format (.json for JSON,
otherwise YAML); --json then prints a JSON summary.`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			exp, err := store.BuildExport(cmd.Context(), db)
			if err != nil {
				return err
			}
			if output == "" {
				if a.jsonOut {
					return a.writeJSON(exp)
				}
				return writeYAML(a.stdout, exp)
			}
			var buf bytes.Buffer
			if strings.EqualFold(filepath.Ext(output), ".json") {
				err = writeJSONTo(&buf, exp)
			} else {
				err = writeYAML(&buf, exp)
			}
			if err != nil {
				return err
			}
			if err := os.WriteFile(output, buf.Bytes(), 0o644); err != nil {
				return withFix(err, "spindle export --output <path in a writable directory>", "")
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"path": output, "vocab": len(exp.Vocab), "judgments": len(exp.Judgments)})
			}
			fmt.Fprintf(a.stdout, "Wrote %d tags and %d judgments to %s.\n", len(exp.Vocab), len(exp.Judgments), output)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file (.json for JSON, otherwise YAML)")
	return cmd
}

func writeYAML(w io.Writer, v any) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return enc.Close()
}
