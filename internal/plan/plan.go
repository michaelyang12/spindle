// Package plan checks and applies playlist plan files: JSON lists of create,
// add, remove, reorder, set, rename, delete and restore operations on
// managed playlists.
package plan

import (
	"encoding/json"
	"errors"

	"github.com/michaelyang12/spindle/internal/planfile"
	"github.com/michaelyang12/spindle/internal/spotify"
)

// Plan is a parsed plan file (format 1, docs/contract/inputs.md).
type Plan = planfile.Plan

// Op is one change. Playlist is a playlist ID, URI or URL, or the name of
// a managed playlist (or of one an earlier op creates or renames).
// Playlists lists several, for a delete or restore of many at once.
type Op = planfile.Op

// Problem is one thing wrong with a plan, located by JSON Pointer.
type Problem = planfile.Problem

// OpNames are the operations a plan may contain.
var OpNames = planfile.OpNames

// InvalidPlanError lists everything wrong with a plan; nothing was changed.
type InvalidPlanError struct {
	Problems  []Problem
	PhasesRun []string
	// Path is the plan file's absolute path, set by the caller that read
	// it; "" for a plan read from stdin.
	Path string
}

func (e *InvalidPlanError) Error() string {
	return (&planfile.InvalidError{Problems: e.Problems}).Error()
}

// StateError means a plan cannot run as checked (never checked, already
// applied, a playlist changed since), or undo has nothing to restore. Fix is
// the command that resolves it; Err is the underlying error, if any.
type StateError struct {
	// Code is the contract error code (docs/contract/errors.md).
	Code string
	Msg  string
	Fix  string
	Note string
	Err  error
	// Details are the code's details (docs/contract/errors.md).
	Details map[string]any
}

func (e *StateError) Error() string { return e.Msg }

func (e *StateError) Unwrap() error { return e.Err }

// Parse reads a plan file; a refused plan is an *InvalidPlanError.
func Parse(data []byte) (*Plan, error) {
	p, err := planfile.Parse(data)
	var ie *planfile.InvalidError
	if errors.As(err, &ie) {
		return nil, &InvalidPlanError{Problems: ie.Problems, PhasesRun: ie.PhasesRun}
	}
	return p, err
}

// document is the plan as recorded in plan_log: the whole file, rationale
// included, in format 1.
func document(p *Plan) string {
	b, err := json.Marshal(p)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// Before is a playlist as the plan found it. Items is its entries in order
// (unavailable ones aside): what a resumed apply replays from and what undo
// restores. It is nil only in plans recorded before spindle kept it.
// Removed means it was not in the user's library (deleted); Public is its
// visibility, nil when unknown.
type Before struct {
	Snapshot    string   `json:"snapshot"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Items       []string `json:"items,omitzero"`
	Public      *bool    `json:"public,omitempty"`
	Removed     bool     `json:"removed,omitempty"`
}

// Request is one Spotify write. Playlist is a playlist ID, or "new:N" for
// the playlist op N creates. A delete removes the playlist from the library
// and leaves its visibility alone; a restore adds it back (and makes it
// public when Public). Both are safe to send twice.
type Request struct {
	Kind        string   `json:"kind"`
	Playlist    string   `json:"playlist"`
	URIs        []string `json:"uris,omitempty"`
	Position    *int     `json:"position,omitempty"`
	Move        *Move    `json:"move,omitempty"`
	Name        *string  `json:"name,omitempty"`
	Description *string  `json:"description,omitempty"`
	Public      bool     `json:"public,omitempty"`
}

func isLibrary(r Request) bool { return r.Kind == "delete" || r.Kind == "restore" }

// LibraryRun is how many requests from i on apply sends together: a run of
// consecutive deletes (or restores), at most spotify.MaxLibraryURIs; 1 for
// any other request.
func LibraryRun(reqs []Request, i int) int {
	if i >= len(reqs) || !isLibrary(reqs[i]) {
		return 1
	}
	n := 1
	for i+n < len(reqs) && reqs[i+n].Kind == reqs[i].Kind && n < spotify.MaxLibraryURIs {
		n++
	}
	return n
}

// Calls is how many Spotify requests apply sends for reqs: one per request,
// except that each run of consecutive deletes (or restores) goes as one
// request per spotify.MaxLibraryURIs playlists.
func Calls(reqs []Request) int {
	n := 0
	for i := 0; i < len(reqs); i += LibraryRun(reqs, i) {
		n++
	}
	return n
}

// State is what a check hands to apply, kept in plan_log.
type State struct {
	Before   map[string]Before   `json:"before"`
	Requests []Request           `json:"requests"`
	Expected map[string][]string `json:"expected"`
	Names    map[string]string   `json:"names"`
	Created  map[string]string   `json:"created"`
	Current  map[string]string   `json:"current"`
	// Pending is the create (its "new:N" key) sent without a recorded
	// answer; a resumed apply looks for the playlist before sending again.
	Pending string `json:"pending,omitempty"`
	// Unsure means the request a stopped apply failed on may have been
	// made (a network error, 5xx or interrupt, not a refusal).
	Unsure bool `json:"unsure,omitempty"`
	// Missing counts each playlist's unavailable entries at check time.
	Missing map[string]int `json:"missing,omitempty"`
	// CheckID is the check an apply runs (0 in a check's own state and in
	// applies recorded before spindle kept it).
	CheckID int64 `json:"check_id,omitempty"`
	// Playlists are the check's playlists in the order it reports them.
	Playlists []StatePlaylist `json:"playlists,omitempty"`
}

// StatePlaylist is what the check found the plan does to one playlist.
// Key is its ID, or "new:N" for the playlist op N creates.
type StatePlaylist struct {
	Key      string `json:"key"`
	Name     string `json:"name"`
	Created  bool   `json:"created,omitempty"`
	Deleted  bool   `json:"deleted,omitempty"`
	Restored bool   `json:"restored,omitempty"`
}
