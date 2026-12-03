package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
)

// printSyncStatus shows sync status for people.
func (a *app) printSyncStatus(d syncStatusDoc) {
	rows := make([][]string, len(d.Steps))
	for i, s := range d.Steps {
		rows[i] = []string{s.Step, "never", "", ""}
		if r := s.LastRun; r != nil {
			when := "-"
			if r.FinishedAt != nil {
				when = ago(*r.FinishedAt)
			}
			rows[i] = []string{s.Step, when, stepResultText(r), countsText(s.Step, flatCounts(s.Step, r.Counts))}
		}
	}
	a.printTable([]string{"STEP", "LAST RUN", "RESULT", "COUNTS"}, rows)
	fmt.Fprintln(a.stdout)
	kinds := d.freshness.Kinds
	account := ""
	if d.Account != nil {
		account = d.Account.UserID
		if d.Account.DisplayName != nil {
			account = *d.Account.DisplayName
		}
	}
	running := ""
	if d.Lock.Held {
		running = "a sync or plan apply is running now"
		if h := d.Lock.Holder; h != nil {
			running = fmt.Sprintf("%s is running now (pid %d, since %s)", h.Command, h.PID, localTime(h.StartedAt))
		}
		running = a.color.cyan(running)
	}
	var offs []string
	for _, b := range d.Backoffs {
		what := "everything"
		if b.Bucket != nil {
			what = *b.Bucket
		}
		cause := "recorded by an older spindle"
		if b.Cause != nil {
			cause = strings.ReplaceAll(*b.Cause, "_", " ")
		}
		offs = append(offs, a.color.red(fmt.Sprintf("%s until %s: %s", what, localTime(b.Until), cause)))
	}
	backoff := strings.Join(offs, "; ")
	if backoff != "" {
		backoff += a.color.dim(" (--force overrides)")
	}
	pending := ""
	if ad, ok := kinds["artist_details"].(contract.ArtistDetailsFreshness); ok && ad.Pending > 0 {
		pending = fmt.Sprintf("%d (up to %d looked up per sync)", ad.Pending, d.Policy.ArtistLookupsPerRun)
		if ad.Paused {
			pending = fmt.Sprintf("%d (lookups paused)", ad.Pending)
		}
	}
	lastPlay, topRead := "", ""
	if p, ok := kinds["plays"].(contract.PlaysFreshness); ok && p.NewestItemAt != nil {
		lastPlay = localTime(*p.NewestItemAt)
	}
	if t, ok := kinds["top"].(contract.FreshnessKind); ok && t.ReadAt != nil {
		topRead = localTime(*t.ReadAt)
	}
	gaps := ""
	if n := len(d.PlayGaps); n > 0 {
		g := d.PlayGaps[0]
		gaps = a.color.yellow(fmt.Sprintf("%d recorded; latest between %s and %s", n, localTime(g.After), localTime(g.Before)))
	}
	attempt := ""
	if la := d.LastAttempt; la != nil {
		attempt = ago(la.At) + ": " + la.Outcome
		if la.ErrorCode != nil {
			attempt += " (" + string(*la.ErrorCode) + ")"
		}
	}
	lastBackup := ""
	if len(d.Backups) > 0 {
		lastBackup = d.Backups[0].Path
	}
	a.printFields(
		"user", a.color.bold(account),
		"last sync", attempt,
		"running", running,
		"back-off", backoff,
		"artists pending", pending,
		"last play", lastPlay,
		"plays lost", gaps,
		"top checked", topRead,
		"database", d.Database.Path+" "+a.color.dim("("+humanBytes(d.Database.Bytes)+")"),
		"last backup", lastBackup,
		"schedule", scheduleText(d.Schedule),
	)
}

func stepResultText(r *contract.SyncStepResult) string {
	switch {
	case r.Error != nil:
		return "error: " + string(r.Error.Code)
	case r.Skip != nil:
		return "skipped: " + strings.ReplaceAll(r.Skip.Reason, "_", " ")
	}
	return r.Status
}

func scheduleText(s syncScheduleSummary) string {
	switch {
	case s.Mechanism == nil:
		return "not supported on " + s.Platform
	case *s.Mechanism == "cron":
		return "cron (spindle schedule status shows the line to add)"
	case !*s.Installed:
		return "not installed (spindle schedule install)"
	case !*s.Loaded:
		return "installed but not loaded (spindle schedule install to reload)"
	}
	parts := []string{"installed"}
	if s.IntervalSeconds != nil {
		parts = append(parts, "every "+(time.Duration(*s.IntervalSeconds)*time.Second).String())
	}
	if r := s.LastRun; r != nil && r.RunCount != nil {
		parts = append(parts, fmt.Sprintf("%d runs", *r.RunCount))
	}
	if r := s.LastRun; r != nil && r.LastExitCode != nil {
		parts = append(parts, fmt.Sprintf("last exit code %d", *r.LastExitCode))
	}
	return strings.Join(parts, ", ")
}

// flatCounts turns a step's typed counts back into the count names the
// text view uses; a null count is left out.
func flatCounts(step string, counts any) map[string]int {
	out := map[string]int{}
	data, err := json.Marshal(counts)
	if err != nil {
		return out
	}
	set := func(k string, v *int) {
		if v != nil {
			out[k] = *v
		}
	}
	saved := func(name string, c contract.SavedCounts) {
		set(name, c.TotalCount)
		set(name+"_added", c.AddedCount)
		set(name+"_removed", c.RemovedCount)
	}
	switch step {
	case "plays":
		var c contract.PlaysCounts
		json.Unmarshal(data, &c)
		set("plays", c.StoredCount)
		set("plays_added", c.AddedCount)
	case "library":
		var c contract.LibraryCounts
		json.Unmarshal(data, &c)
		saved("tracks", c.SavedTracks)
		saved("albums", c.SavedAlbums)
		set("followed", c.FollowedArtists.TotalCount)
		set("followed_removed", c.FollowedArtists.RemovedCount)
	case "playlists":
		var c contract.PlaylistsCounts
		json.Unmarshal(data, &c)
		set("playlists", c.TotalCount)
		set("playlists_updated", c.UpdatedCount)
		set("playlists_removed", c.RemovedCount)
		set("playlist_errors", c.FailedCount)
	case "top":
		var c contract.TopCounts
		json.Unmarshal(data, &c)
		set("top_captures", c.CapturedCount)
	}
	return out
}

// localDate renders the local date of an RFC 3339 timestamp, or s itself
// when it does not parse.
func localDate(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02")
}

// localTime renders an RFC 3339 timestamp in local time, or "" for "".
func localTime(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	return t.Local().Format("2006-01-02 15:04")
}

func ago(s string) string {
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return s
	}
	d := time.Since(t)
	var rel string
	switch {
	case d < time.Minute:
		rel = "just now"
	case d < time.Hour:
		rel = fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		rel = fmt.Sprintf("%dh ago", int(d.Hours()))
	default:
		rel = fmt.Sprintf("%dd ago", int(d.Hours()/24))
	}
	return t.Local().Format("2006-01-02 15:04") + " (" + rel + ")"
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.0f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}
