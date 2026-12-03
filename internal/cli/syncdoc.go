package cli

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// syncDoc is the data of urn:spindle:sync:2.
type syncDoc struct {
	Outcome        string                    `json:"outcome"`
	Skip           *syncRunSkip              `json:"skip"`
	StartedAt      string                    `json:"started_at"`
	DurationMS     int64                     `json:"duration_ms"`
	Steps          []contract.SyncStepResult `json:"steps"`
	ArtistLookups  *syncLookups              `json:"artist_lookups"`
	Warnings       []contract.Problem        `json:"warnings"`
	Requests       contract.RequestCounts    `json:"requests"`
	Waits          []syncWait                `json:"waits"`
	Freshness      *contract.Freshness       `json:"freshness"`
	Backup         *contract.Backup          `json:"backup"`
	BackupsRemoved []string                  `json:"backups_removed"`
}

// syncRunSkip is a run skipped before any step (--skip-if-locked).
type syncRunSkip struct {
	Reason string               `json:"reason"`
	Holder *contract.LockHolder `json:"holder"`
}

type syncLookups struct {
	Cap           int     `json:"cap"`
	LookedUpCount int     `json:"looked_up_count"`
	FailedCount   int     `json:"failed_count"`
	PendingCount  *int    `json:"pending_count"`
	Paused        bool    `json:"paused"`
	PausedReason  *string `json:"paused_reason"`
}

type syncWait struct {
	At         string  `json:"at"`
	Step       string  `json:"step"`
	Bucket     *string `json:"bucket"`
	Cause      string  `json:"cause"`
	HTTPStatus *int    `json:"http_status"`
	WaitMS     int64   `json:"wait_ms"`
}

// syncWarningCodes are the warnings the sync document carries; the others
// a step notices are told to people only.
var syncWarningCodes = []contract.Code{contract.ArtistLookupsPaused, contract.PlaysMaybeMissed}

// syncData builds the run's document data. db may be nil (no database).
func (a *app) syncData(ctx context.Context, db *store.DB, run *syncRun) (syncDoc, error) {
	ctx = context.WithoutCancel(ctx)
	now := a.clock()
	d := syncDoc{Outcome: contract.OutcomeNone, Skip: run.skip, StartedAt: contract.Time(run.started),
		DurationMS: max(now.Sub(run.started).Milliseconds(), 0), Steps: []contract.SyncStepResult{},
		Warnings: []contract.Problem{}, Requests: contract.RequestCounts{ByBucket: map[string]int64{}},
		Waits: []syncWait{}, BackupsRemoved: []string{}}
	if run.skip == nil {
		d.Outcome = syncer.Outcome(run.results)
	}
	ran := false
	for _, r := range run.results {
		d.Steps = append(d.Steps, r.Contract)
		if r.Status == contract.StepSkipped {
			continue
		}
		ran = true
		d.Requests = addRequests(d.Requests, r.Requests)
		d.Warnings = append(d.Warnings, a.syncWarnings(r.Warnings)...)
		d.Waits = append(d.Waits, syncWaits(r)...)
	}
	var err error
	if d.Freshness, err = syncFreshness(ctx, db, now); err != nil {
		return d, err
	}
	if ran && run.lookups != nil {
		d.ArtistLookups = syncLookupsOf(*run.lookups, d.Freshness)
	}
	if run.backupErr != nil {
		w := contract.NewWarning(contract.BackupFailed, "backup failed: "+run.backupErr.Error())
		w.Details = map[string]any{"path": run.backupPath}
		d.Warnings = append(d.Warnings, w)
	}
	if b := run.backup; b != nil {
		if b.Made {
			info, err := store.BackupInfo(b.Path)
			if err != nil {
				return d, err
			}
			d.Backup = &info
		}
		d.BackupsRemoved = append(d.BackupsRemoved, b.Removed...)
	}
	return d, nil
}

func syncFreshness(ctx context.Context, db *store.DB, now time.Time) (*contract.Freshness, error) {
	if db == nil {
		return store.EmptyFreshness(), nil
	}
	return store.Freshness(ctx, db, now)
}

func syncLookupsOf(l syncer.Lookups, fresh *contract.Freshness) *syncLookups {
	out := &syncLookups{Cap: l.Cap, LookedUpCount: l.Done, FailedCount: l.Failed, Paused: l.Paused != ""}
	if ad, ok := fresh.Kinds["artist_details"].(contract.ArtistDetailsFreshness); ok {
		n := ad.Pending
		out.PendingCount = &n
	}
	if l.Paused != "" {
		reason := l.Paused
		out.PausedReason = &reason
	}
	return out
}

func addRequests(a, b contract.RequestCounts) contract.RequestCounts {
	out := contract.RequestCounts{Sent: a.Sent + b.Sent, ByBucket: map[string]int64{}}
	for k, v := range a.ByBucket {
		out.ByBucket[k] += v
	}
	for k, v := range b.ByBucket {
		out.ByBucket[k] += v
	}
	return out
}

// syncWarnings converts a step's warnings the document carries.
func (a *app) syncWarnings(ws []syncer.Warning) []contract.Problem {
	var out []contract.Problem
	for _, w := range ws {
		if !slices.Contains(syncWarningCodes, w.Code) {
			continue
		}
		p := contract.NewWarning(w.Code, w.Message)
		for k, v := range w.Details {
			p.Details[k] = v
		}
		if w.Code == contract.PlaysMaybeMissed {
			p.Actions = a.fixActions("spindle schedule install", "sync every hour so no plays are lost")
		}
		out = append(out, p)
	}
	return out
}

// syncWaits are the client's waits during a step that sync reports: a
// short Retry-After waited out, or a pause before retrying a 5xx or a
// network error.
func syncWaits(r syncer.StepResult) []syncWait {
	var out []syncWait
	for _, w := range r.Waits {
		if w.Cause != "rate_limited" && w.Cause != "spotify_unavailable" {
			continue
		}
		sw := syncWait{At: contract.Time(w.At), Step: r.Step, Cause: w.Cause, WaitMS: w.Duration.Milliseconds()}
		if w.Bucket != "" {
			b := w.Bucket
			sw.Bucket = &b
		}
		if w.HTTPStatus != 0 {
			s := w.HTTPStatus
			sw.HTTPStatus = &s
		}
		out = append(out, sw)
	}
	return out
}

// printSyncTail ends a text sync: artist lookups, warnings that --quiet
// keeps, and a skipped or failed backup.
func (a *app) printSyncTail(d syncDoc, run *syncRun, o syncOptions) {
	if o.quiet {
		for _, r := range run.results {
			for _, w := range r.Warnings {
				fmt.Fprintf(a.stderr, "%s%s: warning: %s\n", a.logStamp, r.Step, w.Message)
			}
		}
	} else if l := d.ArtistLookups; l != nil && (l.LookedUpCount > 0 || l.Paused) {
		line := plural(l.LookedUpCount, "artist looked up", "artists looked up")
		if l.PendingCount != nil && *l.PendingCount > 0 {
			line += fmt.Sprintf(", %d left", *l.PendingCount)
		}
		if l.Paused {
			line += " (paused: " + *l.PausedReason + ")"
		}
		fmt.Fprintf(a.stderr, "%s %s\n", a.errColor.bold(pad("artists", 10, false)), line)
	}
	if run.backupErr != nil {
		fmt.Fprintf(a.stderr, "%s%s backup failed: %v\n", a.logStamp, a.errColor.yellow("warning:"), run.backupErr)
	}
}
