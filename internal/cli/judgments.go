package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v3"

	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
)

const subjectHelp = `<subject> is a Spotify URI or URL, or <type>:<ref> where type is track,
artist, album or playlist and ref is an ID or a name as for spindle show
(for tracks and albums, "artist - title"). Pass - to read subjects from
stdin, one per line.`

// parseSubject turns a subject argument into a library item.
func parseSubject(cmd *cobra.Command, db *store.DB, s string) (store.Subject, error) {
	ctx := cmd.Context()
	s = strings.TrimSpace(s)
	if kind, _, ok := spotify.ParseURI(s); ok {
		if !slices.Contains(store.SubjectTypes, kind) {
			return store.Subject{}, usageError(cmd, fmt.Errorf("cannot judge a %s (subjects: %s)", kind, strings.Join(store.SubjectTypes, ", ")))
		}
		return store.ResolveSubject(ctx, db, kind, s)
	}
	if strings.Contains(s, "spotify.com/") {
		for _, t := range store.SubjectTypes {
			if _, ok := store.ParseRef(t, s); ok && strings.Contains(s, "/"+t+"/") {
				return store.ResolveSubject(ctx, db, t, s)
			}
		}
	}
	if typ, ref, ok := strings.Cut(s, ":"); ok && slices.Contains(store.SubjectTypes, typ) && strings.TrimSpace(ref) != "" {
		return store.ResolveSubject(ctx, db, typ, strings.TrimSpace(ref))
	}
	return store.Subject{}, usageError(cmd, fmt.Errorf("subject %q is not a Spotify URI or URL, or <type>:<ref> such as track:\"Khruangbin - Maria También\"", s))
}

// subjects parses one subject argument, or stdin's lines for "-".
func subjects(cmd *cobra.Command, db *store.DB, arg string) ([]store.Subject, error) {
	refs := []string{arg}
	if arg == "-" {
		refs = nil
		sc := bufio.NewScanner(cmd.InOrStdin())
		for sc.Scan() {
			if line := strings.TrimSpace(sc.Text()); line != "" {
				refs = append(refs, line)
			}
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		if len(refs) == 0 {
			return nil, usageError(cmd, errors.New("no subjects given (stdin was empty)"))
		}
	}
	var out []store.Subject
	for _, r := range refs {
		s, err := parseSubject(cmd, db, r)
		if err != nil {
			return nil, err
		}
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (a *app) tagCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "tag",
		Short: "Record vocabulary tags on tracks, artists, albums and playlists (append-only history)",
		Long: `Tags come from a fixed vocabulary (spindle vocab ls) of moods, energy
levels, contexts and genres; aliases map to it. Every add and remove is kept
as a judgment with its reason; current tags are in the current_tags view.
A subject has one energy level: adding one replaces the previous one.

` + subjectHelp,
	}
	cmd.AddCommand(a.tagChangeCmd("add"), a.tagChangeCmd("remove"), a.tagLsCmd())
	return cmd
}

func (a *app) tagChangeCmd(op string) *cobra.Command {
	var reason string
	use, short, example := "add", "Add tags to a subject", `  spindle tag add track:"Khruangbin - Maria También" warm mid dinner --reason "unhurried groove, soft vocals"
  spindle sql "SELECT 'track:' || id FROM tracks WHERE ..." | spindle tag add - focus --reason "instrumental, steady"`
	var aliases []string
	if op == "remove" {
		aliases = []string{"remove"}
		use, short, example = "rm", "Remove tags from a subject", `  spindle tag rm spotify:track:6Ga9n1uOhK1T1F1oTeNFMw party --reason "too slow for a party"`
	}
	cmd := &cobra.Command{
		Use:     use + " <subject> <tags...> --reason <why>",
		Aliases: aliases,
		Short:   short,
		Long:    short + ". --reason is required: it is stored with each judgment.\n\n" + subjectHelp,
		Example: example,
		Args:    cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if strings.TrimSpace(reason) == "" {
				return usageError(cmd, errors.New("--reason is required: say why, so the judgment can be reviewed later"))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			tags, err := store.LookupTags(cmd.Context(), db, args[1:])
			if err != nil {
				return err
			}
			subs, err := subjects(cmd, db, args[0])
			if err != nil {
				return err
			}
			changes, err := store.ApplyTags(cmd.Context(), db, subs, tags, op, strings.TrimSpace(reason))
			if err != nil {
				return err
			}
			aliases := map[string]string{}
			for _, t := range tags {
				if store.NormalizeTag(t.Given) != t.Name {
					aliases[store.NormalizeTag(t.Given)] = t.Name
				}
			}
			changed := 0
			for _, c := range changes {
				changed += len(c.Changed)
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"op": op, "reason": strings.TrimSpace(reason), "aliases": aliases,
					"changed": changed, "items": changes, "total": len(changes)})
			}
			for given, name := range aliases {
				fmt.Fprintf(a.stdout, "%s is an alias of %s\n", given, name)
			}
			rows := make([][]string, len(changes))
			for i, c := range changes {
				rows[i] = []string{c.Subject.Type, c.Subject.ID, c.Subject.Name, strings.Join(c.Changed, ", "), strings.Join(c.Unchanged, ", "), strings.Join(c.Replaced, ", ")}
			}
			verb := "ADDED"
			already := "ALREADY_TAGGED"
			if op == "remove" {
				verb, already = "REMOVED", "NOT_TAGGED"
			}
			a.printTable([]string{"TYPE", "ID", "NAME", verb, already, "REPLACED"}, rows)
			return nil
		},
	}
	cmd.Flags().StringVar(&reason, "reason", "", "why (required; stored with the judgment)")
	return cmd
}

func (a *app) tagLsCmd() *cobra.Command {
	var typ string
	var limit int
	cmd := &cobra.Command{
		Use:     "ls <tags...>",
		Short:   "List subjects that currently carry all of the given tags",
		Example: `  spindle tag ls focus low --type track`,
		Args:    cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if typ != "" && !slices.Contains(store.SubjectTypes, typ) {
				return usageError(cmd, fmt.Errorf("unknown type %q (types: %s)", typ, strings.Join(store.SubjectTypes, ", ")))
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			tags, err := store.LookupTags(cmd.Context(), db, args)
			if err != nil {
				return err
			}
			names := make([]string, len(tags))
			for i, t := range tags {
				names[i] = t.Name
			}
			const hint = "Add tags or --type to narrow, or pass --limit N (0 for all)."
			res, err := store.TaggedWith(cmd.Context(), db, names, typ, limit, hint)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(res)
			}
			rows := make([][]string, len(res.Items))
			for i, s := range res.Items {
				rows[i] = []string{s.Type, s.ID, s.Name, strings.Join(s.Tags, ", ")}
			}
			a.printRows([]string{"TYPE", "ID", "NAME", "TAGS"}, rows, res.Total, hint)
			return nil
		},
	}
	cmd.Flags().StringVar(&typ, "type", "", "only this subject type ("+strings.Join(store.SubjectTypes, ", ")+")")
	addLimitFlag(cmd, &limit)
	return cmd
}

func (a *app) noteCmd() *cobra.Command {
	return &cobra.Command{
		Use:     `note <subject> "<text>"`,
		Short:   "Record a free-text note about a track, artist, album or playlist (append-only)",
		Long:    "Notes are kept as judgments, newest shown first by spindle show.\n\n" + subjectHelp,
		Example: `  spindle note artist:Khruangbin "Best as a late-night backdrop; avoid mixing with vocal-heavy tracks"`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			subs, err := subjects(cmd, db, args[0])
			if err != nil {
				return err
			}
			var ids []int64
			for _, s := range subs {
				id, err := store.AddNote(cmd.Context(), db, s, args[1])
				if err != nil {
					return err
				}
				ids = append(ids, id)
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"subjects": subs, "judgment_ids": ids})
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
		Short: "List and extend the tag vocabulary (moods, energy levels, contexts, genres) and its aliases",
	}
	var kind string
	ls := &cobra.Command{
		Use:   "ls",
		Short: "List vocabulary tags with their aliases and how many subjects carry them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if kind != "" && !slices.Contains(store.TagKinds, kind) {
				return usageError(cmd, fmt.Errorf("unknown kind %q (kinds: %s)", kind, strings.Join(store.TagKinds, ", ")))
			}
			db, err := a.openDB()
			if err != nil {
				return err
			}
			vocab, err := store.ListVocab(cmd.Context(), db, kind)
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
				rows[i] = []string{v.Kind, v.Name, rank, strconv.Itoa(v.Uses), strings.Join(v.Aliases, ", "), v.Description}
			}
			a.printTable([]string{"KIND", "TAG", "RANK", "USES", "ALIASES", "DESCRIPTION"}, rows)
			return nil
		},
	}
	ls.Flags().StringVar(&kind, "kind", "", "only this kind ("+strings.Join(store.TagKinds, ", ")+")")

	var addKind, description string
	var rank int
	add := &cobra.Command{
		Use:   "add <tag> --kind <kind>",
		Short: "Add a tag to the vocabulary",
		Long: `Adds a tag of kind mood, energy, context or genre. Energy tags need --rank
to place them on the scale (low 10, mid 20, high 30, peak 40). Prefer an
alias (spindle vocab alias) when the tag means the same as an existing one.`,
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
			name := store.NormalizeTag(args[0])
			if err := store.AddVocab(cmd.Context(), db, name, addKind, r, description); err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"added": name, "kind": addKind, "rank": r})
			}
			fmt.Fprintf(a.stdout, "Added %s tag %q.\n", addKind, name)
			return nil
		},
	}
	add.Flags().StringVar(&addKind, "kind", "", "mood, energy, context or genre (required)")
	add.Flags().IntVar(&rank, "rank", 0, "position on the energy scale (energy tags only)")
	add.Flags().StringVar(&description, "description", "", "what the tag means")

	alias := &cobra.Command{
		Use:     "alias <alias> <tag>",
		Short:   "Make another word resolve to a vocabulary tag",
		Example: `  spindle vocab alias mellow calm`,
		Args:    cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			db, err := a.openDB()
			if err != nil {
				return err
			}
			al, tag := store.NormalizeTag(args[0]), store.NormalizeTag(args[1])
			if err := store.AddAlias(cmd.Context(), db, al, tag); err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]string{"alias": al, "tag": tag})
			}
			fmt.Fprintf(a.stdout, "%q now means %q.\n", al, tag)
			return nil
		},
	}
	cmd.AddCommand(ls, add, alias)
	return cmd
}

func (a *app) exportCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{
		Use:   "export",
		Short: "Write the tag vocabulary and the full judgment history as YAML (JSON with --json)",
		Long: `Exports every vocabulary tag with its aliases and every judgment (tag adds,
removes and notes, oldest first) with its subject's name, for review or
backup. Writes to stdout unless --output is given.`,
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
			var buf strings.Builder
			if a.jsonOut {
				err = writeJSONTo(&buf, exp)
			} else {
				err = writeYAML(&buf, exp)
			}
			if err != nil {
				return err
			}
			if err := os.WriteFile(output, []byte(buf.String()), 0o644); err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeJSON(map[string]any{"path": output, "vocab": len(exp.Vocab), "judgments": len(exp.Judgments)})
			}
			fmt.Fprintf(a.stdout, "Wrote %d tags and %d judgments to %s.\n", len(exp.Vocab), len(exp.Judgments), output)
			return nil
		},
	}
	cmd.Flags().StringVarP(&output, "output", "o", "", "write to this file instead of stdout")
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
