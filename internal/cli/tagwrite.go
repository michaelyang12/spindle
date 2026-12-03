package cli

import (
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// writeItem is where a written subject came from and what it resolved to
// (urn:spindle:common:2#/$defs/WriteItem).
type writeItem struct {
	Index    int                   `json:"index"`
	Location *contract.Location    `json:"location"`
	Subject  any                   `json:"subject"`
	Match    *contract.MatchResult `json:"match"`
}

// tagWriteData is the data of urn:spindle:tag.write:2.
type tagWriteData struct {
	Command    string             `json:"command"`
	RecordedAt *string            `json:"recorded_at"`
	Results    []tagSubjectResult `json:"results"`
	Counts     tagWriteCounts     `json:"counts"`
	Warnings   []contract.Problem `json:"warnings"`
}

type tagWriteCounts struct {
	SubjectCount   int `json:"subject_count"`
	JudgmentCount  int `json:"judgment_count"`
	UnchangedCount int `json:"unchanged_count"`
}

type tagSubjectResult struct {
	writeItem
	Status    string                    `json:"status"`
	Reason    string                    `json:"reason"`
	Tags      []tagChangeOut            `json:"tags"`
	Judgments []contract.JudgmentRecord `json:"judgments"`
}

type tagChangeOut struct {
	Op         string             `json:"op"`
	Given      string             `json:"given"`
	Tag        contract.TagRef    `json:"tag"`
	MatchType  string             `json:"match_type"`
	Location   *contract.Location `json:"location"`
	Status     string             `json:"status"`
	JudgmentID *int64             `json:"judgment_id"`
}

// tagRequest is one op of a tag write with where its parts came from:
// tagLocs[op][i] locates op.Add[i] ("add") or op.Remove[i] ("remove").
type tagRequest struct {
	subject resolvedSubject
	op      store.TagOp
	tagLocs map[string][]*contract.Location
}

// tagWriteResult builds the tag.write data from the requests and what
// recording them did (one change per request, in order).
func tagWriteResult(cmd *cobra.Command, q store.Querier, command string, reqs []tagRequest, w store.TagWrite) (*tagWriteData, error) {
	out := &tagWriteData{Command: command, Results: make([]tagSubjectResult, len(reqs)), Warnings: []contract.Problem{}}
	if w.RecordedAt != "" {
		at := contract.StoredTime(w.RecordedAt)
		out.RecordedAt = &at
	}
	subs := make([]resolvedSubject, len(reqs))
	for i, r := range reqs {
		subs[i] = r.subject
		ch := w.Changes[i]
		ref, err := subjectRef(cmd, q, r.subject.subject)
		if err != nil {
			return nil, err
		}
		res := tagSubjectResult{writeItem: writeItem{Index: r.subject.index, Location: r.subject.loc, Subject: ref, Match: r.subject.match},
			Status: "unchanged", Reason: strings.TrimSpace(r.op.Reason), Tags: []tagChangeOut{}, Judgments: ch.Judgments}
		if ch.Recorded() {
			res.Status = "recorded"
		}
		for _, t := range ch.Tags {
			res.Tags = append(res.Tags, tagChangeOut{Op: t.Op, Given: t.Tag.Given, Tag: t.Tag.Ref(), MatchType: t.Tag.MatchType,
				Location: r.tagLocs[t.Op][t.Index], Status: t.Status, JudgmentID: t.JudgmentID})
			if t.Status != "recorded" {
				out.Counts.UnchangedCount++
			}
		}
		out.Counts.JudgmentCount += len(ch.Judgments)
		out.Results[i] = res
	}
	slices.SortStableFunc(out.Results, func(a, b tagSubjectResult) int { return a.Index - b.Index })
	out.Counts.SubjectCount = len(out.Results)
	out.Warnings = append(out.Warnings, editionWarnings(subs)...)
	return out, nil
}

// printTagWrite shows a tag write: alias lines, a summary, and (in tables)
// at most defaultLimit subjects.
func (a *app) printTagWrite(d *tagWriteData) {
	seen := map[string]bool{}
	for _, r := range d.Results {
		for _, t := range r.Tags {
			given := store.NormalizeTag(t.Given)
			if t.MatchType == "exact" || seen[given] {
				continue
			}
			seen[given] = true
			how := "an alias of"
			if t.MatchType == "renamed" {
				how = "renamed to"
			}
			fmt.Fprintf(a.stdout, "%s is %s %s\n", given, how, t.Tag.Tag)
		}
	}
	fmt.Fprintf(a.stdout, "Recorded %s on %s (%d tag changes already as asked).\n",
		plural(d.Counts.JudgmentCount, "judgment", "judgments"), plural(d.Counts.SubjectCount, "subject", "subjects"), d.Counts.UnchangedCount)
	shown := d.Results
	if len(shown) > defaultLimit {
		shown = shown[:defaultLimit]
	}
	rows := make([][]string, len(shown))
	for i, r := range shown {
		var recorded, unchanged, generated []string
		for _, t := range r.Tags {
			sign := "+"
			if t.Op == "remove" {
				sign = "-"
			}
			if t.Status == "recorded" {
				recorded = append(recorded, sign+t.Tag.Tag)
			} else {
				unchanged = append(unchanged, sign+t.Tag.Tag)
			}
		}
		for _, j := range r.Judgments {
			if j.Cause != contract.CauseRequested {
				generated = append(generated, "-"+*j.Tag+" (replaced by "+*j.CauseRef+")")
			}
		}
		typ, id, name := subjectCells(r.Subject)
		rows[i] = []string{typ, id, name, strings.Join(recorded, " "), strings.Join(unchanged, " "), strings.Join(generated, ", ")}
	}
	a.printRows([]string{"TYPE", "ID", "NAME", "RECORDED", "ALREADY_AS_ASKED", "GENERATED"}, rows, len(d.Results), "Pass --json to see every subject.")
}

// subjectCells are the type, ID and display name of a closed subject
// reference.
func subjectCells(ref any) (typ, id, name string) {
	switch x := ref.(type) {
	case contract.TrackRef:
		names := make([]string, len(x.Artists))
		for i, ar := range x.Artists {
			names[i] = ar.Name
		}
		if len(names) == 0 {
			return x.Type, x.ID, x.Name
		}
		return x.Type, x.ID, strings.Join(names, ", ") + " - " + x.Name
	case contract.ArtistRef:
		return x.Type, x.ID, x.Name
	case contract.AlbumRef:
		names := make([]string, len(x.Artists))
		for i, ar := range x.Artists {
			names[i] = ar.Name
		}
		if len(names) == 0 {
			return x.Type, x.ID, x.Name
		}
		return x.Type, x.ID, strings.Join(names, ", ") + " - " + x.Name
	case contract.PlaylistRef:
		return x.Type, x.ID, x.Name
	}
	return "", "", ""
}
