// Package job runs scheduled jobs: plan ops whose tracks come from a
// read-only SQL query over the local database. Each run turns the queries
// into an ordinary plan, then checks and applies it with the plan package,
// so a job's changes are logged and undoable like any plan's.
package job

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/michaelyang12/spindle/internal/store"
)

// Job is a job file: its steps run in order every time the job is due.
type Job struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Every is a duration (12h, 30m) or "sync" for every scheduled run.
	Every  string `json:"every"`
	Limits Limits `json:"limits,omitzero"`
	// Params are bound to :name in the queries. "playlist:<name or ID>"
	// (and track:, artist:, album:) values become the item's ID when the
	// job is added; anything else is passed as given.
	Params map[string]any `json:"params,omitempty"`
	Steps  []Step         `json:"steps"`
}

// Limits cap one run; a run over them applies nothing and leaves a plan to
// review. Unset limits take the defaults.
type Limits struct {
	MaxAdded   *int `json:"max_added,omitempty"`
	MaxRemoved *int `json:"max_removed,omitempty"`
}

// Default limits.
const (
	DefaultMaxAdded   = 100
	DefaultMaxRemoved = 20
)

func (l Limits) Added() int {
	if l.MaxAdded == nil {
		return DefaultMaxAdded
	}
	return *l.MaxAdded
}

func (l Limits) Removed() int {
	if l.MaxRemoved == nil {
		return DefaultMaxRemoved
	}
	return *l.MaxRemoved
}

// Step is a plan op whose tracks come from a query.
type Step struct {
	Op       string   `json:"op"`
	Playlist string   `json:"playlist"`
	Tracks   Selector `json:"tracks"`
	Position *int     `json:"position,omitempty"`
}

// Selector picks tracks: SQL is one read-only query returning a uri column.
type Selector struct {
	SQL string `json:"sql"`
}

// Ops are the plan ops a step may be.
var Ops = []string{"add", "remove", "set"}

// MinEvery is the shortest interval a job may give.
const MinEvery = 15 * time.Minute

// EverySync runs a job on every scheduled run, right after its sync.
const EverySync = "sync"

// Problem is one thing wrong with a job; Err keeps a lookup error's
// candidates.
type Problem struct {
	Where   string
	Message string
	Fix     string
	Err     error
}

// InvalidError lists everything wrong with a job file.
type InvalidError struct{ Problems []Problem }

func (e *InvalidError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "the job has %d problem(s)", len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  " + p.Where + ": " + p.Message)
	}
	return b.String()
}

var (
	nameRe  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	paramRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

const example = `expected {"name": "...", "every": "12h", "steps": [{"op": "add", "playlist": "...", "tracks": {"sql": "SELECT uri FROM ..."}}]}`

// Parse reads a job file strictly and checks everything that needs no
// database.
func Parse(data []byte) (*Job, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var j Job
	err := dec.Decode(&j)
	if err == nil && dec.More() {
		err = errors.New("more than one JSON value")
	}
	if err != nil {
		return nil, &InvalidError{[]Problem{{Where: "job", Message: "not a job file: " + err.Error() + "; " + example, Fix: "spindle job add --help"}}}
	}
	var probs []Problem
	add := func(where, msg string) { probs = append(probs, Problem{Where: where, Message: msg}) }
	if !nameRe.MatchString(j.Name) {
		add("name", fmt.Sprintf("%q is not a job name: use 1 to 64 lower-case letters, digits, - and _, starting with a letter or digit", j.Name))
	}
	if j.Every != EverySync {
		d, err := time.ParseDuration(j.Every)
		switch {
		case j.Every == "":
			add("every", `every is required: a duration such as "12h", or "sync" to run after every scheduled sync`)
		case err != nil:
			add("every", fmt.Sprintf("%q is not a duration such as \"12h\" or \"sync\"", j.Every))
		case d < MinEvery:
			add("every", fmt.Sprintf("every must be at least %s", MinEvery))
		}
	}
	if l := j.Limits.MaxAdded; l != nil && *l < 0 {
		add("limits", "max_added must be 0 or more")
	}
	if l := j.Limits.MaxRemoved; l != nil && *l < 0 {
		add("limits", "max_removed must be 0 or more")
	}
	for _, k := range slices.Sorted(maps.Keys(j.Params)) {
		if !paramRe.MatchString(k) {
			add("params", fmt.Sprintf("%q is not a parameter name (letters, digits and _)", k))
		}
		switch j.Params[k].(type) {
		case string, float64, bool:
		default:
			add("params", fmt.Sprintf("%s must be a string, number or true/false", k))
		}
	}
	if len(j.Steps) == 0 {
		add("job", "no steps")
	}
	for i, s := range j.Steps {
		where := fmt.Sprintf("step %d", i+1)
		if s.Op != "" {
			where += " (" + s.Op + ")"
		}
		if !slices.Contains(Ops, s.Op) {
			add(where, fmt.Sprintf("unknown op %q (job steps: %s)", s.Op, strings.Join(Ops, ", ")))
		}
		if strings.TrimSpace(s.Playlist) == "" {
			add(where, "playlist is required (an ID, URI, URL, or the exact name of a managed playlist)")
		}
		if s.Position != nil && s.Op != "add" {
			add(where, "only add takes position")
		}
		if s.Position != nil && *s.Position < 0 {
			add(where, "position must be 0 or more")
		}
		if err := store.CheckReadOnlyQuery(s.Tracks.SQL); err != nil {
			add(where, "tracks.sql: "+err.Error())
			continue
		}
		body, _, _ := store.SplitStatement(s.Tracks.SQL)
		for _, p := range QueryParams(body) {
			if _, ok := j.Params[p]; !ok && p != "job" {
				add(where, fmt.Sprintf("tracks.sql uses :%s, which params does not define", p))
			}
		}
	}
	if len(probs) > 0 {
		return nil, &InvalidError{probs}
	}
	return &j, nil
}

// QueryParams lists the named parameters (:name, @name, $name) a query
// uses outside quotes, each once.
func QueryParams(body string) []string {
	var out []string
	for i := 0; i < len(body); i++ {
		c := body[i]
		switch {
		case c == '\'' || c == '"' || c == '`' || c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			j := strings.IndexByte(body[i+1:], end)
			if j < 0 {
				return out
			}
			i += j + 1
		case (c == ':' || c == '@' || c == '$') && i+1 < len(body):
			j := i + 1
			for j < len(body) && (body[j] == '_' || body[j] >= 'a' && body[j] <= 'z' || body[j] >= 'A' && body[j] <= 'Z' || j > i+1 && body[j] >= '0' && body[j] <= '9') {
				j++
			}
			if j > i+1 && !slices.Contains(out, body[i+1:j]) {
				out = append(out, body[i+1:j])
			}
			i = j - 1
		}
	}
	return out
}

// Resolve returns a copy of the job with playlists and item params turned
// into IDs, as the stored definition keeps them.
func Resolve(ctx context.Context, q store.Querier, j *Job) (*Job, error) {
	out := *j
	out.Steps = slices.Clone(j.Steps)
	out.Params = make(map[string]any, len(j.Params))
	var probs []Problem
	for i, s := range out.Steps {
		id, err := store.ResolvePlaylistExact(ctx, q, s.Playlist)
		if err != nil {
			probs = append(probs, Problem{Where: fmt.Sprintf("step %d (%s)", i+1, s.Op), Message: err.Error(), Err: err})
			continue
		}
		out.Steps[i].Playlist = id
	}
	for _, k := range slices.Sorted(maps.Keys(j.Params)) {
		v := j.Params[k]
		ref, ok := v.(string)
		typ, rest, typed := strings.Cut(ref, ":")
		if !ok || !typed || !slices.Contains(store.SubjectTypes, typ) {
			out.Params[k] = v
			continue
		}
		var id string
		var err error
		if typ == "playlist" {
			id, err = store.ResolvePlaylistExact(ctx, q, rest)
		} else {
			var s store.Subject
			s, err = store.ResolveSubject(ctx, q, typ, rest)
			id = s.ID
		}
		if err != nil {
			probs = append(probs, Problem{Where: "params." + k, Message: err.Error(), Err: err})
			continue
		}
		out.Params[k] = id
	}
	if len(probs) > 0 {
		return nil, &InvalidError{probs}
	}
	return &out, nil
}

// Canonical is the job's JSON with keys in a fixed order.
func (j *Job) Canonical() string {
	b, _ := json.Marshal(j)
	return string(b)
}

// Hash identifies a job's definition.
func (j *Job) Hash() string {
	sum := sha256.Sum256([]byte(j.Canonical()))
	return hex.EncodeToString(sum[:])
}

// Interval is how long after a run the job is due again; 0 for every
// scheduled run.
func (j *Job) Interval() time.Duration {
	if j.Every == EverySync {
		return 0
	}
	d, _ := time.ParseDuration(j.Every)
	return d
}

// slack lets a job whose interval is a whole number of hours run on the
// hourly scheduled run even when that run starts a little early.
const slack = 5 * time.Minute

// Due reports whether a job that last ran at lastRun (RFC 3339, "" for
// never) is due at now.
func (j *Job) Due(lastRun string, now time.Time) bool {
	if lastRun == "" || j.Interval() == 0 {
		return true
	}
	t, err := time.Parse(time.RFC3339, lastRun)
	if err != nil {
		return true
	}
	return !now.Before(t.Add(j.Interval() - slack))
}

// NextRun is when the job is next due, zero when it is due at the next
// scheduled run.
func (j *Job) NextRun(lastRun string) time.Time {
	t, err := time.Parse(time.RFC3339, lastRun)
	if lastRun == "" || err != nil || j.Interval() == 0 {
		return time.Time{}
	}
	return t.Add(j.Interval())
}

// Load parses a stored job definition.
func Load(row *store.Job) (*Job, error) {
	var j Job
	if err := json.Unmarshal([]byte(row.Definition), &j); err != nil {
		return nil, fmt.Errorf("job %s: stored definition: %w", row.Name, err)
	}
	return &j, nil
}
