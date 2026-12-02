package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/michaelyang12/spindle/internal/syncer"
)

// countNames names sync counts for people (one, many). Counts named by a
// flag are 1 when something happened and print without a number.
var countNames = map[string][2]string{
	"plays":                  {"play", "plays"},
	"tracks":                 {"liked song", "liked songs"},
	"albums":                 {"saved album", "saved albums"},
	"followed":               {"followed artist", "followed artists"},
	"playlists":              {"playlist", "playlists"},
	"playlist_errors":        {"playlist unreadable", "playlists unreadable"},
	"artist_lookups":         {"artist looked up", "artists looked up"},
	"artists_pending":        {"artist left to look up", "artists left to look up"},
	"top_captures":           {"ranking changed", "rankings changed"},
	"artist_tags_fetched":    {"artist tagged", "artists tagged"},
	"track_tags_fetched":     {"track tagged", "tracks tagged"},
	"tags_not_found":         {"not on Last.fm", "not on Last.fm"},
	"tag_errors":             {"lookup failed", "lookups failed"},
	"artists_untagged":       {"artist untagged", "artists untagged"},
	"tracks_untagged":        {"track untagged", "tracks untagged"},
	"lastfm_requests":        {"Last.fm request", "Last.fm requests"},
	"plays_maybe_missed":     {"some plays may be missing"},
	"top_skipped":            {"checked within the last 20h"},
	"artist_lookups_skipped": {"artist lookups paused"},
	"tags_skipped":           {"skipped: no Last.fm key"},
}

// countsText renders a step's non-zero counts for people, in the step's
// own order: "4 liked songs (+4 new), 1 followed artist".
func countsText(step string, counts map[string]int) string {
	keys := syncer.CountKeys(step)
	for k := range counts {
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
		}
	}
	var parts []string
	for _, k := range keys {
		n := counts[k]
		if n == 0 {
			continue
		}
		if i := strings.LastIndex(k, "_"); i > 0 && counts[k[:i]] != 0 && slices.Contains([]string{"added", "removed", "updated"}, k[i+1:]) {
			continue
		}
		var part string
		names, known := countNames[k]
		switch {
		case known && names[1] == "":
			part = names[0]
		case known:
			part = plural(n, names[0], names[1])
		default:
			part = fmt.Sprintf("%d %s", n, strings.ReplaceAll(k, "_", " "))
		}
		var changes []string
		if a := counts[k+"_added"]; a > 0 {
			changes = append(changes, fmt.Sprintf("+%d new", a))
		}
		if u := counts[k+"_updated"]; u > 0 {
			changes = append(changes, fmt.Sprintf("%d updated", u))
		}
		if r := counts[k+"_removed"]; r > 0 {
			changes = append(changes, fmt.Sprintf("-%d removed", r))
		}
		if len(changes) > 0 {
			part += " (" + strings.Join(changes, ", ") + ")"
		}
		parts = append(parts, part)
	}
	return strings.Join(parts, ", ")
}

// stepLine is one finished sync step: its name, what it did, the Spotify
// requests it made and how long it took.
func stepLine(s style, r syncer.StepResult) string {
	name := s.bold(pad(r.Step, 10, false))
	if r.Skipped != "" {
		return name + " " + s.dim("skipped: "+r.Skipped)
	}
	what := countsText(r.Step, r.Counts)
	if what == "" {
		what = "nothing to do"
	}
	var cost []string
	if r.Requests > 0 {
		cost = append(cost, plural(int(r.Requests), "request", "requests"))
	}
	cost = append(cost, r.Duration)
	line := name + " " + what + s.dim(" · "+strings.Join(cost, ", "))
	if r.Error != "" {
		line = s.red(pad(r.Step, 10, false)) + " " + s.red("error: "+r.Error)
		if what != "nothing to do" {
			line += s.dim("  (" + what + ")")
		}
	}
	for _, w := range r.Warnings {
		line += "\n" + strings.Repeat(" ", 11) + s.yellow("warning:") + " " + w
	}
	return line
}

var spinner = []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}

// syncProgress prints sync's step lines. On a terminal the running step
// shows as a live line, with a spinner and the time spent, that its result
// replaces; other lines written meanwhile (waits, notes) go above it.
type syncProgress struct {
	mu    sync.Mutex
	w     io.Writer
	s     style
	live  bool
	step  string
	start time.Time
	frame int
	shown bool
	stop  chan struct{}
}

func (p *syncProgress) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clear()
	n, err := p.w.Write(b)
	p.draw()
	return n, err
}

func (p *syncProgress) begin(step string) {
	if !p.live {
		return
	}
	p.mu.Lock()
	p.step, p.start, p.frame = step, time.Now(), 0
	p.draw()
	p.mu.Unlock()
	stop := make(chan struct{})
	p.stop = stop
	go func() {
		t := time.NewTicker(100 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				p.mu.Lock()
				p.frame++
				p.draw()
				p.mu.Unlock()
			}
		}
	}()
}

func (p *syncProgress) end(r syncer.StepResult) {
	if p.stop != nil {
		close(p.stop)
		p.stop = nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.clear()
	p.step = ""
	fmt.Fprintln(p.w, stepLine(p.s, r))
}

func (p *syncProgress) draw() {
	if !p.live || p.step == "" {
		return
	}
	elapsed := time.Since(p.start).Truncate(time.Second)
	fmt.Fprintf(p.w, "\r\x1b[K%s %s %s", p.s.cyan(spinner[p.frame%len(spinner)]), p.s.bold(p.step), p.s.dim(elapsed.String()))
	p.shown = true
}

func (p *syncProgress) clear() {
	if p.shown {
		io.WriteString(p.w, "\r\x1b[K")
		p.shown = false
	}
}
