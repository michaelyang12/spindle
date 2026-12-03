package contract

// DoneTotal is a count of done out of total.
type DoneTotal struct {
	Done  int `json:"done"`
	Total int `json:"total"`
}

// Progress is plan apply progress in two units: steps (spindle's resume
// cursor) and Spotify requests after batching.
type Progress struct {
	Steps           DoneTotal `json:"steps"`
	SpotifyRequests DoneTotal `json:"spotify_requests"`
}

// RequestCounts are the HTTP requests a command sent to Spotify, every
// attempt counted, by quota bucket.
type RequestCounts struct {
	Sent     int64            `json:"sent"`
	ByBucket map[string]int64 `json:"by_bucket"`
}

// Sub is the requests sent since an earlier count.
func (r RequestCounts) Sub(earlier RequestCounts) RequestCounts {
	out := RequestCounts{Sent: r.Sent - earlier.Sent, ByBucket: map[string]int64{}}
	for b, n := range r.ByBucket {
		if d := n - earlier.ByBucket[b]; d > 0 {
			out.ByBucket[b] = d
		}
	}
	return out
}

// PlanSource is where a plan was read from: a file (absolute path) or
// stdin (no path).
type PlanSource struct {
	Kind string  `json:"kind"`
	Path *string `json:"path"`
}
