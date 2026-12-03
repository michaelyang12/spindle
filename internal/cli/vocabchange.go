package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// vocabChangeData is the data of urn:spindle:vocab.change:2.
type vocabChangeData struct {
	Command      string                `json:"command"`
	Action       string                `json:"action"`
	Tag          *store.VocabTag       `json:"tag"`
	OldName      *string               `json:"old_name"`
	OldNameState *string               `json:"old_name_state"`
	Alias        *string               `json:"alias"`
	Reason       *string               `json:"reason"`
	Match        *contract.MatchResult `json:"match"`
	RecordedAt   *string               `json:"recorded_at"`
	Affected     []affectedOut         `json:"affected"`
	Counts       vocabChangeCounts     `json:"counts"`
}

type affectedOut struct {
	Subject   any                       `json:"subject"`
	Judgments []contract.JudgmentRecord `json:"judgments"`
}

type vocabChangeCounts struct {
	AffectedCount int `json:"affected_count"`
	JudgmentCount int `json:"judgment_count"`
}

func optional(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// reportVocabChange writes urn:spindle:vocab.change:2, or a sentence.
// reason is --reason of vocab rename and rm ("" for the others).
func (a *app) reportVocabChange(cmd *cobra.Command, db *store.DB, command, reason string, ch store.VocabChange) error {
	d := vocabChangeData{Command: command, Action: ch.Action, Tag: ch.Tag, OldName: optional(ch.OldName), OldNameState: optional(ch.OldNameState),
		Alias: optional(ch.Alias), Reason: optional(strings.TrimSpace(reason)), Match: ch.Match, RecordedAt: contract.StoredTimeOrNull(ch.RecordedAt),
		Affected: make([]affectedOut, len(ch.Affected)), Counts: vocabChangeCounts{AffectedCount: len(ch.Affected), JudgmentCount: ch.JudgmentCount()}}
	for i, af := range ch.Affected {
		ref, err := subjectRef(cmd, db, af.Subject)
		if err != nil {
			return err
		}
		d.Affected[i] = affectedOut{Subject: ref, Judgments: af.Judgments}
	}
	if a.jsonOut {
		return a.writeDoc("vocab.change", d, nil)
	}
	tag := ""
	if ch.Tag != nil {
		tag = ch.Tag.Name
	}
	switch ch.Action {
	case "added":
		fmt.Fprintf(a.stdout, "Added %s tag %q.\n", ch.Tag.Kind, tag)
	case "revived":
		fmt.Fprintf(a.stdout, "Revived %s tag %q.\n", ch.Tag.Kind, tag)
	case "alias_added":
		fmt.Fprintf(a.stdout, "%q now means %q.\n", ch.Alias, tag)
	case "alias_removed":
		fmt.Fprintf(a.stdout, "%q no longer means %q.\n", ch.Alias, tag)
	case "renamed", "merged", "swapped":
		fmt.Fprintf(a.stdout, "%s %q into %q; re-tagged %s.\n", strings.ToUpper(ch.Action[:1])+ch.Action[1:], ch.OldName, tag,
			plural(len(ch.Affected), "subject", "subjects"))
		if ch.OldNameState == "alias" {
			fmt.Fprintf(a.stdout, "%q is now an alias of %q (spindle vocab unalias %s frees the name).\n", ch.OldName, tag, store.ShellQuote(ch.OldName))
		} else {
			fmt.Fprintf(a.stdout, "%q stays retired for its judgments and resolves to %q.\n", ch.OldName, tag)
		}
	case "deleted":
		fmt.Fprintf(a.stdout, "Deleted %q (it was never used).\n", ch.OldName)
	default:
		fmt.Fprintf(a.stdout, "Retired %q; removed it from %s. Its history stays in spindle export.\n", ch.OldName,
			plural(len(ch.Affected), "subject", "subjects"))
	}
	return nil
}
