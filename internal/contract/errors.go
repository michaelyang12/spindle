package contract

import "time"

// ErrorDocument is what a command prints on stderr when it fails with
// --json (docs/contract/errors.md).
type ErrorDocument struct {
	Schema   string `json:"schema"`
	Contract string `json:"contract"`
	Error    Error  `json:"error"`
}

// Error is the error object. Every key is always present.
type Error struct {
	Code     Code           `json:"code"`
	ExitCode int            `json:"exit_code"`
	Message  string         `json:"message"`
	Details  map[string]any `json:"details"`
	Retry    *Retry         `json:"retry"`
	Match    any            `json:"match"`
	Problems []Problem      `json:"problems"`
	Actions  []Action       `json:"actions"`
	Partial  *Partial       `json:"partial"`
}

// Partial is the work a failed command did, as the data of its result
// schema.
type Partial struct {
	Schema string `json:"schema"`
	Data   any    `json:"data"`
}

// Problem is one bad item of a batch, a plan or an argument list, or one
// warning.
type Problem struct {
	Code     Code           `json:"code"`
	ExitCode *int           `json:"exit_code"`
	Severity string         `json:"severity"`
	Message  string         `json:"message"`
	Location *Location      `json:"location"`
	Related  []Location     `json:"related"`
	Phase    *string        `json:"phase"`
	Value    any            `json:"value"`
	Match    any            `json:"match"`
	Details  map[string]any `json:"details"`
	Actions  []Action       `json:"actions"`
}

// NewProblem builds an error problem with its exit code filled in.
func NewProblem(code Code, msg string, loc *Location) Problem {
	e := code.ExitCode()
	return Problem{Code: code, ExitCode: &e, Severity: "error", Message: msg, Location: loc,
		Related: []Location{}, Details: map[string]any{}, Actions: []Action{}}
}

// NewWarning builds a warning problem.
func NewWarning(code Code, msg string) Problem {
	return Problem{Code: code, Severity: "warning", Message: msg, Related: []Location{}, Details: map[string]any{}, Actions: []Action{}}
}

// Location says where in an input a problem is.
type Location struct {
	Source  string  `json:"source"`
	Path    *string `json:"path"`
	Line    *int    `json:"line"`
	Column  *int    `json:"column"`
	Arg     *int    `json:"arg"`
	Pointer *string `json:"pointer"`
}

// ArgLocation locates the i-th positional argument (0-based).
func ArgLocation(i int) *Location {
	p := ""
	return &Location{Source: "args", Arg: &i, Pointer: &p}
}

// LineLocation locates a JSON Lines value: line n of path, or of stdin when
// path is "".
func LineLocation(path string, n int, pointer string) *Location {
	l := &Location{Source: "stdin", Line: &n, Pointer: &pointer}
	if path != "" {
		l.Source, l.Path = "file", &path
	}
	return l
}

// FileLocation locates a value in a JSON document read from path, or from
// stdin when path is "".
func FileLocation(path, pointer string) *Location {
	l := &Location{Source: "stdin", Pointer: &pointer}
	if path != "" {
		l.Source, l.Path = "file", &path
	}
	return l
}

// Action is something that can be done next.
type Action struct {
	Kind                 string           `json:"kind"`
	Description          string           `json:"description"`
	Argv                 []string         `json:"argv"`
	Params               map[string]Param `json:"params"`
	NotBefore            *string          `json:"not_before"`
	RequiresConfirmation bool             `json:"requires_confirmation"`
	SpendsQuota          []string         `json:"spends_quota"`
	Shell                *string          `json:"shell"`
	URL                  *string          `json:"url"`
}

// Param describes a {name} placeholder of an action's argv.
type Param struct {
	Type         string  `json:"type"`
	From         *string `json:"from"`
	MustNotExist bool    `json:"must_not_exist"`
	Default      *string `json:"default"`
	Description  string  `json:"description"`
}

// Retry says when and how to retry a retry-class failure.
type Retry struct {
	NotBefore         string  `json:"not_before"`
	RetryAfterSeconds *int    `json:"retry_after_seconds"`
	Scope             string  `json:"scope"`
	Bucket            *string `json:"bucket"`
	Cause             string  `json:"cause"`
	Source            string  `json:"source"`
}

// NewRetry builds a retry at until. bucket "" means scope all for Spotify
// causes and local for the others.
func NewRetry(until time.Time, after time.Duration, bucket string, cause Code, source string) *Retry {
	r := &Retry{NotBefore: Time(until), Scope: "local", Cause: string(cause), Source: source}
	switch cause {
	case RateLimited, QuotaExceeded:
		r.Scope = "all"
		if bucket != "" {
			r.Scope, r.Bucket = "bucket", &bucket
		}
	}
	if after > 0 {
		s := int((after + time.Second - 1) / time.Second)
		r.RetryAfterSeconds = &s
	}
	return r
}
