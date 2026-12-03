package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/store"
)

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
			refs, where, err := readSubjectRefs(cmd, args[:len(args)-1])
			if err != nil {
				return err
			}
			subs, ids, err := store.AddNotes(cmd.Context(), db, text, func(q store.Querier) ([]store.Subject, error) {
				return resolveSubjects(cmd, q, refs, where)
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
