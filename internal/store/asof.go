package store

import (
	"database/sql/driver"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
)

// asOf is the evaluation time (guarantee G2): spindle --as-of sets it for
// one command; zero means now.
var asOf atomic.Pointer[time.Time]

// SetAsOf sets the evaluation time spindle_now() reports; the zero time
// resets it to now.
func SetAsOf(t time.Time) {
	if t.IsZero() {
		asOf.Store(nil)
		return
	}
	asOf.Store(&t)
}

// AsOf is the evaluation time: the one SetAsOf set, or now.
func AsOf() time.Time {
	if t := asOf.Load(); t != nil {
		return *t
	}
	return time.Now()
}

func init() {
	// spindle_now() is the evaluation time as ISO 8601 UTC text with
	// milliseconds; time-dependent views (track_affinity's play decay) use
	// it instead of 'now', so --as-of reaches them.
	sqlite.MustRegisterScalarFunction("spindle_now", 0, func(*sqlite.FunctionContext, []driver.Value) (driver.Value, error) {
		return AsOf().UTC().Format("2006-01-02T15:04:05.000Z"), nil
	})
}
