package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/store"
)

// binding is what one plan apply runs (guarantee G7): a check to apply from
// its first step, a stopped apply of that check to resume, or a finished
// apply to replay.
type binding struct {
	row     *store.PlanLog // the check, or the apply to resume or replay
	checkID int64
	resumed bool
	replay  bool
}

// bind finds what applying the plan with hash runs. checkID 0 binds to the
// newest check of the plan.
func bind(ctx context.Context, db *store.DB, file, hash string, checkID int64, now time.Time) (*binding, error) {
	recheck := "spindle plan check " + store.ShellQuote(file)
	latest, err := store.LatestPlanLog(ctx, db, hash, "check")
	if err != nil {
		return nil, err
	}
	if checkID == 0 {
		if latest == nil {
			return legacyBinding(ctx, db, hash, recheck)
		}
		checkID = latest.ID
	}
	check, err := store.PlanLogByID(ctx, db, checkID)
	if err != nil {
		return nil, err
	}
	if check == nil || check.Action != "check" {
		return nil, &StateError{Code: string(contract.CheckExpired), Msg: fmt.Sprintf("there is no check %d (checks no apply ran are deleted after 30 days)", checkID),
			Fix: recheck, Note: "check the plan again and apply that check", Details: map[string]any{"check_id": checkID}}
	}
	if check.Hash != hash {
		return nil, &StateError{Code: string(contract.CheckMismatch), Msg: fmt.Sprintf("the plan is not the one check %d checked (it changed since)", checkID),
			Fix: recheck, Note: "plan apply runs exactly what plan check showed",
			Details: map[string]any{"check_id": checkID, "check_plan_hash": check.Hash, "file_plan_hash": hash}}
	}
	applied, err := applyOfCheck(ctx, db, hash, checkID)
	if err != nil {
		return nil, err
	}
	superseded := latest != nil && latest.ID > checkID
	switch {
	case applied != nil && applied.Status == "ok":
		return &binding{row: applied, checkID: checkID, replay: true}, nil
	case superseded:
		return nil, &StateError{Code: string(contract.CheckSuperseded), Msg: fmt.Sprintf("check %d was replaced by check %d of the same plan", checkID, latest.ID),
			Fix: fmt.Sprintf("spindle plan apply %s --check-id %d", store.ShellQuote(file), latest.ID), Note: "apply the newest check, after reviewing its diff",
			Details: map[string]any{"check_id": checkID, "latest_check_id": latest.ID}}
	case applied != nil:
		return &binding{row: applied, checkID: checkID, resumed: true}, nil
	case now.Sub(parseTime(check.CreatedAt)) > CheckTTL:
		return nil, &StateError{Code: string(contract.CheckExpired), Msg: fmt.Sprintf("check %d is more than 30 days old", checkID),
			Fix: recheck, Note: "check the plan again and apply that check", Details: map[string]any{"check_id": checkID}}
	}
	return &binding{row: check, checkID: checkID}, nil
}

// legacyBinding handles a plan with no check left: applies recorded before
// checks were kept with their apply.
func legacyBinding(ctx context.Context, db *store.DB, hash, recheck string) (*binding, error) {
	last, err := store.LatestPlanLog(ctx, db, hash, "apply")
	if err != nil {
		return nil, err
	}
	if last == nil {
		return nil, &StateError{Code: string(contract.NotChecked), Msg: "this plan has not been checked (or it changed since its check)", Fix: recheck,
			Note: "plan apply runs exactly what plan check showed"}
	}
	st, err := loadState(last)
	if err != nil {
		return nil, err
	}
	id, err := checkIDOf(ctx, db, st, hash, last.ID)
	if err != nil {
		return nil, err
	}
	return &binding{row: last, checkID: id, resumed: last.Status != "ok", replay: last.Status == "ok"}, nil
}

// applyOfCheck is the apply that ran check checkID, or nil.
func applyOfCheck(ctx context.Context, db *store.DB, hash string, checkID int64) (*store.PlanLog, error) {
	applies, err := store.AppliesOf(ctx, db, hash, checkID)
	if err != nil {
		return nil, err
	}
	for i := range applies {
		st, err := loadState(&applies[i])
		if err != nil {
			return nil, err
		}
		id, err := checkIDOf(ctx, db, st, hash, applies[i].ID)
		if err != nil {
			return nil, err
		}
		if id == checkID {
			return &applies[i], nil
		}
	}
	return nil, nil
}

// replayResult is a finished apply's result as applying its check again
// reports it: outcome already_applied, with this invocation's (empty)
// requests, waits and duration.
func replayResult(ctx context.Context, db *store.DB, b *binding, p *Plan, source contract.PlanSource, start time.Time) (*ApplyResult, error) {
	stored, err := store.PlanLogResult(ctx, db, b.row.ID)
	if err != nil {
		return nil, err
	}
	var out *ApplyResult
	if stored != nil {
		out = &ApplyResult{}
		if err := json.Unmarshal(stored, out); err != nil {
			return nil, fmt.Errorf("apply %d: stored result: %w", b.row.ID, err)
		}
	} else {
		// Applies from before spindle kept results: rebuilt from the state,
		// without what was read back.
		st, err := loadState(b.row)
		if err != nil {
			return nil, err
		}
		st.CheckID = b.checkID
		a := &applier{db: db, st: st, planID: b.row.ID, done: b.row.Done, hash: b.row.Hash, source: source,
			description: p.Description, run: newRun(nil), startedAt: startedAt(b.row.CreatedAt)}
		if out, err = a.result(ctx, "already_applied", nil); err != nil {
			return nil, err
		}
		if b.row.FinishedAt != "" {
			f := startedAt(b.row.FinishedAt)
			out.FinishedAt = &f
		}
	}
	out.Outcome = "already_applied"
	out.CheckID = nonZero(b.checkID)
	out.Requests = contract.RequestCounts{ByBucket: map[string]int64{}}
	out.Waits = []ApplyWait{}
	out.DurationMS = time.Since(start).Milliseconds()
	return out, nil
}
