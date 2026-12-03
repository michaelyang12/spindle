package plan

import (
	"context"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/planfile"
	"github.com/michaelyang12/spindle/internal/store"
)

// LogEntry is one recorded check or apply: an item of
// urn:spindle:plan.log:2. Resume is left to the caller, which builds
// actions.
type LogEntry struct {
	ID          int64               `json:"id"`
	Action      string              `json:"action"`
	CheckID     *int64              `json:"check_id"`
	ApplyID     *int64              `json:"apply_id"`
	Status      string              `json:"status"`
	Resumable   bool                `json:"resumable"`
	Resume      *contract.Action    `json:"resume"`
	PlanHash    string              `json:"plan_hash"`
	Description *string             `json:"description"`
	Undoes      *planfile.Undoes    `json:"undoes"`
	Source      contract.PlanSource `json:"source"`
	CreatedAt   string              `json:"created_at"`
	FinishedAt  *string             `json:"finished_at"`
	ExpiresAt   *string             `json:"expires_at"`
	Progress    contract.Progress   `json:"progress"`
	Unsure      bool                `json:"unsure"`
	Error       *LogError           `json:"error"`
}

// LogError is why a stopped apply stopped.
type LogError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// LogOptions selects and pages the log. LockHeld reports whether a
// process holds sync.lock, which tells a running apply from one that was
// interrupted.
type LogOptions struct {
	ApplyOnly     bool
	Limit, Offset int
	LockHeld      func() bool
}

// LogOrder is the log's order: newest first.
var LogOrder = []string{"-id"}

// Log lists recorded checks and applies, newest first.
func Log(ctx context.Context, db *store.DB, opts LogOptions) (contract.List[LogEntry], error) {
	rows, codes, err := store.AllPlanLog(ctx, db)
	if err != nil {
		return contract.List[LogEntry]{}, err
	}
	// The newest check of each plan, and the apply that ran each check.
	newestCheck, ranBy := map[string]int64{}, map[int64]int64{}
	entries := make([]LogEntry, 0, len(rows))
	for i := range rows {
		l := &rows[i]
		st, err := loadState(l)
		if err != nil {
			return contract.List[LogEntry]{}, err
		}
		if l.Action == "check" && newestCheck[l.Hash] == 0 {
			newestCheck[l.Hash] = l.ID
		}
		e := logEntry(l, st, codes[i])
		if l.Action == "apply" {
			if e.CheckID, err = applyCheckID(ctx, db, st, l); err != nil {
				return contract.List[LogEntry]{}, err
			}
			if e.CheckID != nil {
				ranBy[*e.CheckID] = l.ID
			}
		}
		entries = append(entries, e)
	}
	locked := opts.LockHeld != nil && opts.LockHeld()
	var out []LogEntry
	for _, e := range entries {
		newer := newestCheck[e.PlanHash] > e.ID
		switch {
		case e.Action == "check":
			if a, ok := ranBy[e.ID]; ok {
				e.ApplyID = &a
			} else {
				exp := contract.Time(parseTime(e.CreatedAt).Add(CheckTTL))
				e.ExpiresAt = &exp
			}
			if newer {
				e.Status = "superseded"
			}
		case e.Status == "ok":
		case newer:
			e.Status = "superseded"
		case e.Status == "running" && !locked:
			e.Status = "interrupted"
		}
		e.Resumable = e.Action == "apply" && (e.Status == "interrupted" || e.Status == "stopped")
		if !e.Resumable {
			e.Unsure = false
		}
		if e.Status != "stopped" {
			e.Error = nil
		}
		if opts.ApplyOnly && e.Action != "apply" {
			continue
		}
		out = append(out, e)
	}
	return contract.Page(out, opts.Limit, opts.Offset, LogOrder), nil
}

// logEntry is a row as recorded, before the statuses that depend on later
// rows and on sync.lock.
func logEntry(l *store.PlanLog, st *State, code string) LogEntry {
	e := LogEntry{ID: l.ID, Action: l.Action, Status: l.Status, PlanHash: l.Hash, CreatedAt: contract.Time(parseTime(l.CreatedAt)),
		Source: contract.PlanSource{Kind: "stdin"}, Unsure: st.Unsure}
	if l.File != "" {
		path := l.File
		e.Source = contract.PlanSource{Kind: "file", Path: &path}
	}
	if p, err := planfile.Parse([]byte(l.Plan)); err == nil {
		e.Description, e.Undoes = p.Description, p.Undoes
	}
	done := 0
	if l.Action == "apply" {
		id := l.ID
		e.ApplyID, done = &id, min(l.Done, len(st.Requests))
		if l.FinishedAt != "" {
			f := contract.Time(parseTime(l.FinishedAt))
			e.FinishedAt = &f
		}
	} else {
		id := l.ID
		e.CheckID = &id
	}
	e.Progress = contract.Progress{Steps: contract.DoneTotal{Done: done, Total: len(st.Requests)},
		SpotifyRequests: contract.DoneTotal{Done: Calls(st.Requests[:done]), Total: Calls(st.Requests)}}
	if l.Status == "partial" {
		e.Status = "stopped"
		if code == "" {
			code = string(contract.Internal)
		}
		e.Error = &LogError{Code: code, Message: l.Error}
	}
	return e
}

func applyCheckID(ctx context.Context, db *store.DB, st *State, l *store.PlanLog) (*int64, error) {
	id, err := checkIDOf(ctx, db, st, l.Hash, l.ID)
	return nonZero(id), err
}

func parseTime(s string) time.Time {
	t, _ := time.Parse(time.RFC3339, s)
	return t
}
