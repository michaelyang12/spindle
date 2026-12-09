package job

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/plan"
	"github.com/michaelyang12/spindle/internal/store"
)

// StepResult is what one step's query chose.
type StepResult struct {
	Step     int    `json:"step"`
	Op       string `json:"op"`
	Playlist string `json:"playlist"`
	// Rows is how many rows the query returned; Tracks how many tracks the
	// step passes to the plan after leaving out what it cannot use.
	Rows   int `json:"rows"`
	Tracks int `json:"tracks"`
	// NotTracks counts rows that are not Spotify tracks (NULL, local files,
	// episodes); Remembered counts tracks an add step put in before.
	NotTracks  int    `json:"not_tracks"`
	Remembered int    `json:"remembered"`
	Note       string `json:"note,omitempty"`
}

// Rendered is the plan a job's queries produced; its Ops are empty when
// there is nothing to do.
type Rendered struct {
	Plan  *plan.Plan   `json:"plan"`
	Steps []StepResult `json:"steps"`
}

// Description names the job, its definition and the run in a job's plan:
// a stopped apply is resumed only under the definition that made it.
func Description(j *Job, now time.Time) string {
	return fmt.Sprintf("job %s (%s), %s", j.Name, j.Hash()[:12], now.UTC().Format(time.RFC3339))
}

// madeBy reports whether a job's plan was made under definition j.
func madeBy(p *plan.Plan, j *Job) bool {
	return strings.HasPrefix(p.Description, fmt.Sprintf("job %s (%s), ", j.Name, j.Hash()[:12]))
}

// OpsHash identifies a rendered plan's changes, whatever its description.
func OpsHash(p *plan.Plan) string {
	b, _ := json.Marshal(p.Ops)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Render runs each step's query on a read-only connection and builds the
// plan. j must be resolved (playlists and params are IDs).
func Render(ctx context.Context, db *store.DB, j *Job, now time.Time) (*Rendered, error) {
	ro, err := store.OpenReadOnly(db.Path)
	if err != nil {
		return nil, err
	}
	defer ro.Close()
	out := &Rendered{Plan: &plan.Plan{Description: Description(j, now)}, Steps: []StepResult{}}
	for i, s := range j.Steps {
		sr := StepResult{Step: i + 1, Op: s.Op, Playlist: s.Playlist}
		uris, err := queryTracks(ctx, ro, j, s.Tracks.SQL, &sr)
		if err != nil {
			return nil, fmt.Errorf("step %d (%s): %w", i+1, s.Op, err)
		}
		if s.Op == "add" {
			seen, err := store.JobTracks(ctx, db, j.Name, s.Playlist)
			if err != nil {
				return nil, err
			}
			kept := uris[:0:0]
			for _, u := range uris {
				if seen[u] {
					sr.Remembered++
				} else {
					kept = append(kept, u)
				}
			}
			uris = kept
		}
		sr.Tracks = len(uris)
		switch {
		case s.Op == "set" && len(uris) == 0:
			sr.Note = "the query returned no tracks; set would empty the playlist, so the step was skipped"
		case len(uris) == 0:
		case s.Op == "add":
			out.Plan.Ops = append(out.Plan.Ops, plan.Op{Op: "add", Playlist: s.Playlist, Tracks: uris, Position: s.Position})
		case s.Op == "remove":
			out.Plan.Ops = append(out.Plan.Ops, plan.Op{Op: "remove", Playlist: s.Playlist, Tracks: uris, AllCopies: true})
		case s.Op == "set":
			out.Plan.Ops = append(out.Plan.Ops, plan.Op{Op: "set", Playlist: s.Playlist, Tracks: uris})
		}
		out.Steps = append(out.Steps, sr)
	}
	return out, nil
}

// queryTracks runs one step's query and returns the track URIs in its uri
// column, each once, in order.
func queryTracks(ctx context.Context, ro *sql.DB, j *Job, query string, sr *StepResult) ([]string, error) {
	if err := store.CheckReadOnlyQuery(query); err != nil {
		return nil, err
	}
	body, _, _ := store.SplitStatement(query)
	var args []any
	for _, p := range QueryParams(body) {
		v, ok := j.Params[p]
		if p == "job" && !ok {
			v, ok = j.Name, true
		}
		if !ok {
			return nil, fmt.Errorf("tracks.sql uses :%s, which params does not define", p)
		}
		args = append(args, sql.Named(p, v))
	}
	rows, err := ro.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("tracks.sql: %w", err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	col := -1
	for k, c := range cols {
		if strings.EqualFold(c, "uri") {
			col = k
			break
		}
	}
	if col < 0 {
		return nil, fmt.Errorf("tracks.sql must return a uri column (it returns %s)", strings.Join(cols, ", "))
	}
	var uris []string
	seen := map[string]bool{}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for k := range vals {
		ptrs[k] = &vals[k]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		sr.Rows++
		var s string
		switch v := vals[col].(type) {
		case string:
			s = v
		case []byte:
			s = string(v)
		}
		u, ok := plan.TrackURI(s)
		if !ok || !strings.HasPrefix(u, "spotify:track:") {
			sr.NotTracks++
			continue
		}
		if !seen[u] {
			seen[u] = true
			uris = append(uris, u)
		}
	}
	return uris, rows.Err()
}
