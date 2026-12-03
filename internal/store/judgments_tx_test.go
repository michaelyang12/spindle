package store_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/michaelyang12/spindle/internal/fakespotify"
	"github.com/michaelyang12/spindle/internal/store"
)

// otherWriterBlocked reports whether a second process could start a write
// transaction now, without waiting.
func otherWriterBlocked(t *testing.T, path string) bool {
	t.Helper()
	ctx := context.Background()
	other, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	conn, err := other.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, `PRAGMA busy_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		if !store.IsBusy(err) {
			t.Fatalf("begin: %v", err)
		}
		return true
	}
	tx.Rollback()
	return false
}

// TestJudgmentBatchesResolveInsideTheWriteTransaction checks that tag and
// note batches resolve their subjects and tags while holding the write
// lock, so no vocab rename or rm can land between the check and the write,
// and that a refused batch records nothing.
func TestJudgmentBatchesResolveInsideTheWriteTransaction(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "spindle.db")
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seed(t, db)
	if otherWriterBlocked(t, path) {
		t.Fatal("another writer is blocked before any batch runs")
	}

	changes, err := store.RecordTagOps(ctx, db, func(q store.Querier) ([]store.TagOp, error) {
		if !otherWriterBlocked(t, path) {
			t.Error("tags resolved without holding the write lock")
		}
		s, err := store.ResolveSubject(ctx, q, "track", fakespotify.TrackMaria)
		if err != nil {
			return nil, err
		}
		tags, err := store.LookupTags(ctx, q, []string{"warm"})
		if err != nil {
			return nil, err
		}
		return store.TagOpsFor([]store.Subject{s}, tags, "add", "why")
	})
	if err != nil || len(changes.Changes) != 1 || len(changes.Changes[0].Judgments) != 1 {
		t.Fatalf("record = %+v, %v", changes, err)
	}

	at, notes, err := store.AddNotes(ctx, db, "a note", func(q store.Querier) ([]store.Subject, error) {
		if !otherWriterBlocked(t, path) {
			t.Error("note subjects resolved without holding the write lock")
		}
		s, err := store.ResolveSubject(ctx, q, "track", fakespotify.TrackMaria)
		return []store.Subject{s}, err
	})
	if err != nil || at == "" || len(notes) != 1 || notes[0].Status != "recorded" {
		t.Fatalf("note = %+v %v, %v", at, notes, err)
	}

	var before int
	if err := db.QueryRow(`SELECT count(*) FROM judgments`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	refused := errors.New("refused")
	if _, err := store.RecordTagOps(ctx, db, func(store.Querier) ([]store.TagOp, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatalf("tag prepare error = %v, want it returned as is", err)
	}
	if _, _, err := store.AddNotes(ctx, db, "x", func(store.Querier) ([]store.Subject, error) { return nil, refused }); !errors.Is(err, refused) {
		t.Fatalf("note prepare error = %v, want it returned as is", err)
	}
	// One bad op refuses the whole batch, including the good op before it.
	tags, err := store.LookupTags(ctx, db, []string{"dark"})
	if err != nil {
		t.Fatal(err)
	}
	s, err := store.ResolveSubject(ctx, db, "track", fakespotify.TrackMaria)
	if err != nil {
		t.Fatal(err)
	}
	var invalid *store.InvalidError
	if _, err := store.RecordTagOps(ctx, db, func(store.Querier) ([]store.TagOp, error) {
		return []store.TagOp{{Subject: s, Add: tags, Reason: "ok"}, {Subject: s, Add: tags}}, nil
	}); !errors.As(err, &invalid) {
		t.Fatalf("op without a reason = %v, want an InvalidError", err)
	}
	var after int
	if err := db.QueryRow(`SELECT count(*) FROM judgments`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("refused batches recorded %d judgments", after-before)
	}
}
