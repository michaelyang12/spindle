package cli

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/store"
)

// printCheck shows a check's diff for people.
func (a *app) printCheck(res *plan.CheckResult, file string, limit int) {
	s := a.color
	head := s.bold(fmt.Sprintf("Check %d of %s", res.CheckID, file)) + s.dim(" ("+res.PlanHash[:12]+")")
	if res.Description != nil && *res.Description != "" {
		head += ": " + *res.Description
	}
	fmt.Fprintln(a.stdout, head)
	entries := func(sign string, es []plan.DiffEntry, color func(string) string) {
		shown := es
		if limit > 0 && len(es) > limit {
			shown = es[:limit]
		}
		for _, e := range shown {
			label := diffLabel(e)
			if e.Why != nil {
				label += s.dim("  (" + *e.Why + ")")
			}
			fmt.Fprintf(a.stdout, "  %s %s  %s\n", color(sign), s.dim(fmt.Sprintf("%3d", e.Position+1)), color(label))
		}
		if len(shown) < len(es) {
			fmt.Fprintln(a.stdout, s.dim(fmt.Sprintf("    and %d more (--limit 0 shows all)", len(es)-len(shown))))
		}
	}
	for _, pc := range res.Playlists {
		fmt.Fprintln(a.stdout)
		id := ""
		if pc.ID != nil {
			id = *pc.ID
		}
		switch {
		case pc.Created:
			vis := "private"
			if c := pc.Changes.Public; c != nil && c.To {
				vis = "public"
			}
			fmt.Fprintf(a.stdout, "%s  %s\n", s.bold(pc.Name), s.cyan("(new, "+vis+")"))
		case pc.Deleted:
			fmt.Fprintf(a.stdout, "%s  %s  %s\n", s.bold(pc.Name), s.dim(id), s.red("(deleted: removed from your library)"))
		case pc.Restored:
			label := "(restored to your library)"
			if c := pc.Changes.Public; c != nil && c.To {
				label = "(restored to your library, public)"
			}
			fmt.Fprintf(a.stdout, "%s  %s  %s\n", s.bold(pc.Name), s.dim(id), s.cyan(label))
		default:
			fmt.Fprintf(a.stdout, "%s  %s\n", s.bold(pc.Name), s.dim(id))
		}
		if c := pc.Changes.Name; c != nil && c.From != nil && *c.From != c.To {
			fmt.Fprintf(a.stdout, "  %s %q\n", s.yellow("renamed from"), *c.From)
		}
		if c := pc.Changes.Description; c != nil && !pc.Created {
			fmt.Fprintf(a.stdout, "  %s %q\n", s.yellow("description:"), c.To)
		}
		requests := pc.Progress.SpotifyRequests.Total
		// Deletes and restores go to Spotify together and count only in
		// the total.
		if (pc.Deleted || pc.Restored) && len(pc.Added)+len(pc.Removed)+pc.MoveCount == 0 {
			line := "  keeps its " + plural(pc.AfterTrackCount, "track", "tracks")
			if requests > 0 {
				line += "; " + plural(requests, "request", "requests")
			}
			fmt.Fprintln(a.stdout, s.dim(line))
			continue
		}
		before := 0
		if pc.BeforeTrackCount != nil {
			before = *pc.BeforeTrackCount
		}
		summary := fmt.Sprintf("  %d -> %s: %d added, %d removed", before, plural(pc.AfterTrackCount, "track", "tracks"), len(pc.Added), len(pc.Removed))
		if pc.MoveCount > 0 {
			summary += ", reordered with " + plural(pc.MoveCount, "move", "moves")
		}
		fmt.Fprintln(a.stdout, s.dim(summary+"; "+plural(requests, "request", "requests")))
		entries("+", pc.Added, s.green)
		entries("-", pc.Removed, s.red)
	}
	fmt.Fprintln(a.stdout)
	for _, w := range res.Warnings {
		where := ""
		if w.Location != nil && w.Location.Pointer != nil && *w.Location.Pointer != "" {
			where = *w.Location.Pointer + ": "
		}
		a.warn("%s%s", where, w.Message)
	}
	fmt.Fprintf(a.stdout, "%s. Once the user agrees, apply with: %s\n",
		plural(res.Progress.SpotifyRequests.Total, "Spotify request", "Spotify requests"), s.command("spindle plan apply "+store.ShellQuote(file)))
}

// diffLabel names a diff entry for people: "artists - title", else its
// name, else its URI.
func diffLabel(e plan.DiffEntry) string {
	if e.Track != nil {
		names := make([]string, len(e.Track.Artists))
		for i, ar := range e.Track.Artists {
			names[i] = ar.Name
		}
		if len(names) > 0 {
			return strings.Join(names, ", ") + " - " + e.Track.Name
		}
		return e.Track.Name
	}
	if e.Name != nil {
		return *e.Name
	}
	return e.URI
}

// printApply shows an apply's result for people.
func (a *app) printApply(res *plan.ApplyResult) {
	verb := map[string]string{"resumed": "Resumed and finished", "already_applied": "Already applied:"}[res.Outcome]
	if verb == "" {
		verb = "Applied"
	}
	check := "its check"
	if res.CheckID != nil {
		check = fmt.Sprintf("check %d", *res.CheckID)
	}
	requests := res.Progress.SpotifyRequests.Total
	fmt.Fprintf(a.stdout, "%s apply %d of %s %s\n", a.color.green(verb), res.ApplyID, check,
		a.color.dim("("+plural(requests, "Spotify request", "Spotify requests")+")"))
	rows := make([][]string, len(res.Playlists))
	for i, p := range res.Playlists {
		note := ""
		switch {
		case p.Created:
			note = "new"
		case p.Deleted:
			note = "deleted"
		case p.Restored:
			note = "restored"
		case !p.Changed:
			note = "unchanged"
		}
		id, tracks, snap := "", "", ""
		if p.ID != nil {
			id = *p.ID
		}
		if p.TrackCount != nil {
			tracks = strconv.Itoa(*p.TrackCount)
		}
		if p.SnapshotID != nil {
			snap = *p.SnapshotID
		}
		rows[i] = []string{id, p.Name, tracks, snap, note}
	}
	a.printTable([]string{"ID", "NAME", "TRACKS", "SNAPSHOT_ID", ""}, rows)
	for _, w := range res.Warnings {
		a.warn("%s", w.Message)
	}
	if requests > 0 {
		fmt.Fprintf(a.stdout, "Undo with: %s\n", a.color.command(fmt.Sprintf("spindle undo --apply %d -o undo.json", res.ApplyID)))
	}
}

// printPlanLog shows the plan log for people.
func (a *app) printPlanLog(res contract.List[plan.LogEntry]) {
	rows := make([][]string, len(res.Items))
	for i, e := range res.Items {
		file, desc := "-", ""
		if e.Source.Path != nil {
			file = *e.Source.Path
		}
		if e.Description != nil {
			desc = *e.Description
		}
		steps := e.Progress.Steps
		rows[i] = []string{strconv.FormatInt(e.ID, 10), e.Action, e.Status, fmt.Sprintf("%d/%d", steps.Done, steps.Total),
			localTime(e.CreatedAt), file, desc}
	}
	a.printRows([]string{"ID", "ACTION", "STATUS", "STEPS", "WHEN", "FILE", "DESCRIPTION"}, rows, res.Total, limitHint)
	for _, e := range res.Items {
		if !e.Resumable || e.Resume == nil {
			continue
		}
		why := e.Status
		if e.Error != nil {
			why = e.Error.Message
		}
		fmt.Fprintf(a.stdout, "%s (%s); resume with: %s\n", a.color.yellow(fmt.Sprintf("Apply %d %s", e.ID, e.Status)), why, a.color.command(actionText(*e.Resume)))
	}
}

// printUndo shows a written undo plan for people.
func (a *app) printUndo(output string, res undoData) {
	fmt.Fprintf(a.stdout, "Wrote %s: %s.\n", a.color.bold(output), *res.Plan.Description)
	for _, u := range res.Playlists {
		var parts []string
		if u.RemoveCount > 0 {
			parts = append(parts, "removes "+plural(u.RemoveCount, "track", "tracks"))
		}
		if u.AddCount > 0 {
			parts = append(parts, "adds "+plural(u.AddCount, "track", "tracks"))
		}
		if u.Reorder {
			parts = append(parts, "reorders")
		}
		if u.Restore {
			parts = append([]string{"restores it to your library"}, parts...)
		}
		if u.Rename {
			parts = append(parts, "restores the name and description")
		}
		if u.Delete {
			parts = append(parts, "deletes it")
		}
		fmt.Fprintf(a.stdout, "  %s: %s\n", a.color.bold(u.Name), strings.Join(parts, ", "))
		if len(u.LaterApplies) > 0 {
			later := make([]string, len(u.LaterApplies))
			for i, id := range u.LaterApplies {
				later[i] = strconv.FormatInt(id, 10)
			}
			fmt.Fprintf(a.stdout, "    %s %s\n", a.color.yellow("also undoes what later applies changed:"), strings.Join(later, ", "))
		}
		for _, s := range u.SkippedLocalURIs {
			fmt.Fprintf(a.stdout, "    %s %s\n", a.color.yellow("cannot restore local file"), s)
		}
		for _, s := range u.KeptLocalCopyURIs {
			fmt.Fprintf(a.stdout, "    %s %s (removing one would remove them all)\n", a.color.yellow("keeps extra copies of local file"), s)
		}
	}
	fmt.Fprintf(a.stdout, "Review it with: %s\n", a.color.command("spindle plan check "+store.ShellQuote(output)))
}
