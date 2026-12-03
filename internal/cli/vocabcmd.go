package cli

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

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
