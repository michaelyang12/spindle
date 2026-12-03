package cli

import (
	"errors"
	"fmt"
	"github.com/michaelyang12/spindle/internal/contract"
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
			inputs, err := readSubjectInputs(cmd, args[:len(args)-1])
			if err != nil {
				return err
			}
			var subs []resolvedSubject
			at, results, err := store.AddNotes(cmd.Context(), db, text, func(q store.Querier) ([]store.Subject, error) {
				if subs, err = resolveSubjects(cmd, q, inputs); err != nil {
					return nil, err
				}
				out := make([]store.Subject, len(subs))
				for i, r := range subs {
					out[i] = r.subject
				}
				return out, nil
			})
			if err != nil {
				return err
			}
			data, err := noteWriteResult(cmd, db, strings.TrimSpace(text), at, subs, results)
			if err != nil {
				return err
			}
			if a.jsonOut {
				return a.writeDoc("note.write", data, nil)
			}
			for _, r := range data.Results {
				typ, id, name := subjectCells(r.Subject)
				verb := "Noted on"
				if r.Status == "already_noted" {
					verb = "Already noted on"
				}
				fmt.Fprintf(a.stdout, "%s %s %s (%s).\n", verb, typ, name, id)
			}
			return nil
		},
	}
}

// noteWriteData is the data of urn:spindle:note.write:2.
type noteWriteData struct {
	Text       string             `json:"text"`
	RecordedAt *string            `json:"recorded_at"`
	Results    []noteResult       `json:"results"`
	Counts     noteWriteCounts    `json:"counts"`
	Warnings   []contract.Problem `json:"warnings"`
}

type noteResult struct {
	writeItem
	Status string             `json:"status"`
	Note   contract.NoteEntry `json:"note"`
}

type noteWriteCounts struct {
	SubjectCount      int `json:"subject_count"`
	RecordedCount     int `json:"recorded_count"`
	AlreadyNotedCount int `json:"already_noted_count"`
}

func noteWriteResult(cmd *cobra.Command, q store.Querier, text, at string, subs []resolvedSubject, results []store.NoteResult) (*noteWriteData, error) {
	out := &noteWriteData{Text: text, RecordedAt: contract.StoredTimeOrNull(at), Results: make([]noteResult, len(subs)), Warnings: editionWarnings(subs)}
	for i, r := range subs {
		ref, err := subjectRef(cmd, q, r.subject)
		if err != nil {
			return nil, err
		}
		res := results[i]
		out.Results[i] = noteResult{writeItem: writeItem{Index: r.index, Location: r.loc, Subject: ref, Match: r.match}, Status: res.Status, Note: res.Note}
		if res.Status == "recorded" {
			out.Counts.RecordedCount++
		} else {
			out.Counts.AlreadyNotedCount++
		}
	}
	out.Counts.SubjectCount = len(out.Results)
	return out, nil
}
