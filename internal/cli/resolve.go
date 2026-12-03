package cli

import (
	"errors"
	"fmt"
	"strconv"

	"github.com/spf13/cobra"

	"github.com/michaelyang12/spindle/internal/contract"
	"github.com/michaelyang12/spindle/internal/resolve"
	"github.com/michaelyang12/spindle/internal/spotify"
	"github.com/michaelyang12/spindle/internal/store"
	"github.com/michaelyang12/spindle/internal/syncer"
)

// maxSearches caps the queries one resolve run searches Spotify for; each
// costs one or two catalog requests.
const maxSearches = 50

// resolveLimit is resolve's default --limit: candidates per result.
const resolveLimit = 5

// resolveData is the data of urn:spindle:resolve:2.
type resolveData struct {
	Outcome string          `json:"outcome"`
	Counts  resolveCounts   `json:"counts"`
	Results []resolveResult `json:"results"`
}

type resolveCounts struct {
	Query     int `json:"query_count"`
	Unique    int `json:"unique_count"`
	Ambiguous int `json:"ambiguous_count"`
	None      int `json:"none_count"`
	Deferred  int `json:"deferred_count"`
}

type resolveResult struct {
	Index          int                   `json:"index"`
	Line           *int                  `json:"line"`
	Why            *string               `json:"why"`
	Status         string                `json:"status"`
	DeferredReason *contract.Code        `json:"deferred_reason"`
	Retry          *contract.Retry       `json:"retry"`
	Match          *contract.MatchResult `json:"match"`
}

// deferral is why the Spotify searches of a run stopped: the error, its
// code (the deferred reason) and when to retry.
type deferral struct {
	err   error
	code  contract.Code
	retry *contract.Retry
}

// deferrable are the codes that defer a query instead of failing the run.
var deferrable = map[contract.Code]bool{
	contract.BackedOff: true, contract.RateLimited: true, contract.QuotaExceeded: true, contract.AuthRequired: true,
	contract.ConfigMissing: true, contract.SpotifyUnavailable: true, contract.RunCap: true,
}

func (a *app) resolveCmd() *cobra.Command {
	var force bool
	var limit, offset int
	cmd := &cobra.Command{
		Use:   `resolve "<artist> - <title>"...`,
		Short: "Match \"artist - title\" to a track: the library first, then Spotify search",
		Long: `Matches each query to a track by the rules of docs/contract/matching.md.
The library is looked up first, with no request. Only a query the library
has no match for (status none) is searched on Spotify: one or two catalog
requests, not cached, so resolve only what you will use. At most 50 queries
are searched per run. Pass - to read queries from stdin as JSON Lines
(urn:spindle:resolve-line:1): a JSON string, {"query": "...", "why": "..."}
or {"artists": ["..."], "title": "...", "why": "..."}, matched as that one
reading; why is echoed on the result.

Each result has status unique (the match is top), ambiguous, none, or
deferred when its Spotify search could not run: a back-off, a rate limit
or used-up quota met during the run, no login or client ID, Spotify
failing, or the per-run cap. resolve exits 0 when no query is deferred;
otherwise it fails with the first deferred reason, and the results are in
the error's partial data. --limit and --offset page each result's
candidates.

Like sync, resolve does not call Spotify while a back-off is recorded for
the catalog quota (override with --force), records one when it is
rate-limited, and ends one when Spotify answers a search in its scope.`,
		Example: `  spindle resolve "Men I Trust - Show Me How"
  printf '%s\n' '"Tycho - Awake"' '{"artists":["Four Tet"],"title":"Baby","why":"for the focus mix"}' | spindle resolve - --json`,
		Args: cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := checkPage(cmd, limit, offset); err != nil {
				return err
			}
			queries, err := readResolveInputs(cmd, args)
			if err != nil {
				return err
			}
			db, err := a.existingDB()
			if err != nil {
				return err
			}
			r := &resolveRun{a: a, cmd: cmd, db: db, force: force,
				opts: store.MatchOptions{Types: []string{"track"}, Limit: limit, Offset: offset}}
			data, runErr := r.run(queries)
			if data == nil {
				return runErr
			}
			if a.jsonOut {
				if runErr != nil {
					return a.writeResult("resolve", data, runErr)
				}
				return a.writeDoc("resolve", data, nil)
			}
			a.printResolve(queries, data)
			return runErr
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "call Spotify even while a rate-limit back-off is recorded")
	addPageFlags(cmd, &limit, &offset, resolveLimit)
	return cmd
}

// resolveRun is one resolve invocation.
type resolveRun struct {
	a      *app
	cmd    *cobra.Command
	db     *store.DB
	force  bool
	opts   store.MatchOptions
	client *spotify.Client
	// stop is set once Spotify searches cannot go on; every later query
	// that needs one is deferred with it.
	stop     *deferral
	searched int
	// apiErr is the Spotify error that stopped the run, for EndBackoffs.
	apiErr error
}

// run matches every query: the library pass for all, then the Spotify
// searches. data is nil when the run failed before matching.
func (r *resolveRun) run(queries []resolveInput) (*resolveData, error) {
	ctx := r.cmd.Context()
	type pass struct {
		query contract.Query
		cands []store.Scored
		match *contract.MatchResult
	}
	passes := make([]pass, len(queries))
	var problems []problem
	for i, in := range queries {
		opts := r.opts
		opts.Interp = in.interp
		query, cands, err := store.Candidates(ctx, r.db, in.raw, opts)
		var km *store.KindMismatchError
		if errors.As(err, &km) {
			problems = append(problems, newProblem(in.loc, err))
			continue
		}
		if err != nil {
			return nil, err
		}
		m, err := store.Finish(ctx, r.db, query, cands, opts)
		if err != nil {
			return nil, err
		}
		passes[i] = pass{query, cands, m}
	}
	if len(problems) > 0 {
		return nil, &batchError{msg: fmt.Sprintf("%s of %d are not tracks; nothing was resolved",
			plural(len(problems), "query", "queries"), len(queries)), problems: problems}
	}
	if err := r.checkBackoff(); err != nil {
		return nil, err
	}
	data := &resolveData{Outcome: "complete", Results: make([]resolveResult, len(queries))}
	var first *deferral
	for i, in := range queries {
		p := passes[i]
		res := resolveResult{Index: i, Line: in.loc.Line, Why: in.why, Status: p.match.Status, Match: p.match}
		if p.match.Status == "none" && !store.IsReference(in.raw) {
			m, d, err := r.search(in.raw, p.query, p.cands)
			if err != nil {
				return nil, errors.Join(err, r.endBackoffs())
			}
			if d != nil {
				code := d.code
				res.Status, res.DeferredReason, res.Retry = "deferred", &code, d.retry
				if first == nil {
					first = d
				}
			} else {
				res.Status, res.Match = m.Status, m
			}
		}
		data.Results[i] = res
		data.Counts.add(res.Status)
	}
	if err := r.endBackoffs(); err != nil {
		return nil, err
	}
	if first == nil {
		return data, nil
	}
	data.Outcome = "partial"
	return data, fmt.Errorf("%s of %d could not be searched on Spotify: %w",
		plural(data.Counts.Deferred, "query", "queries"), len(queries), first.err)
}

func (c *resolveCounts) add(status string) {
	c.Query++
	switch status {
	case "unique":
		c.Unique++
	case "ambiguous":
		c.Ambiguous++
	case "none":
		c.None++
	case "deferred":
		c.Deferred++
	}
}

// checkBackoff defers every search while the catalog quota is backed off,
// unless --force.
func (r *resolveRun) checkBackoff() error {
	b, ok, err := syncer.BackedOff(r.cmd.Context(), r.db, spotify.BucketCatalog)
	if err != nil || !ok || r.force {
		return err
	}
	r.stop = &deferral{err: backedOff(b, ""), code: contract.BackedOff, retry: backoffRetry(b)}
	return nil
}

// search runs the Spotify fallback for one query whose library status is
// none, returning its match over library and Spotify candidates, or the
// deferral that kept it from running. err is a failure that ends the run.
func (r *resolveRun) search(raw string, query contract.Query, lib []store.Scored) (*contract.MatchResult, *deferral, error) {
	if r.stop != nil {
		return nil, r.stop, nil
	}
	if r.searched == maxSearches {
		now := r.a.clock()
		return nil, &deferral{
			err: &cliError{err: fmt.Errorf("one run searches Spotify for at most %d queries", maxSearches), code: contract.RunCap,
				note: "rerun resolve with the deferred queries"},
			code: contract.RunCap, retry: contract.NewRetry(now, 0, "", contract.RunCap, "heuristic"),
		}, nil
	}
	if r.client == nil {
		client, err := r.a.spotifyClient()
		if err != nil {
			d, err := r.halt(err)
			return nil, d, err
		}
		r.client = client
	}
	r.searched++
	ctx := r.cmd.Context()
	skip := map[string]bool{}
	for _, c := range lib {
		skip[c.ID] = true
	}
	found, err := resolve.Search(ctx, r.client, raw, skip, r.a.clock())
	if err != nil {
		var rl *spotify.RateLimitError
		if errors.As(err, &rl) {
			if rerr := syncer.RecordRateLimit(ctx, r.db, rl); rerr != nil {
				return nil, nil, errors.Join(err, rerr)
			}
		}
		r.apiErr = err
		d, err := r.halt(err)
		return nil, d, err
	}
	m, err := store.Finish(ctx, r.db, query, append(lib, found...), r.opts)
	return m, nil, err
}

// halt stops the searches with err when its code defers queries;
// otherwise err fails the run.
func (r *resolveRun) halt(err error) (*deferral, error) {
	ce := r.a.classify(err)
	if !deferrable[ce.Code] {
		return nil, err
	}
	r.stop = &deferral{err: err, code: ce.Code, retry: ce.Retry}
	return r.stop, nil
}

// endBackoffs ends the back-offs the searches showed to be over, as every
// command that calls Spotify does.
func (r *resolveRun) endBackoffs() error {
	if r.client == nil {
		return nil
	}
	return syncer.EndBackoffs(r.cmd.Context(), r.db, r.client, r.apiErr)
}

// printResolve shows one row per query: its status and best candidate.
func (a *app) printResolve(queries []resolveInput, data *resolveData) {
	rows := make([][]string, len(data.Results))
	for i, res := range data.Results {
		status, uri, name, album, source := res.Status, "", "", "", ""
		c := res.Match.Top
		switch {
		case res.Status == "deferred":
			status += " (" + string(*res.DeferredReason) + ")"
		case c == nil && res.Match.Candidates.Total > 0:
			first := res.Match.Candidates.Items
			name = plural(res.Match.Candidates.Total, "candidate", "candidates")
			if len(first) > 0 {
				name += ", first: " + matchLabel(first[0].Entity)
			}
		}
		if c != nil {
			_, _, _, album, uri = entityCells(c.Entity)
			name, source = matchLabel(c.Entity), c.Source
		}
		rows[i] = []string{strconv.Itoa(res.Index + 1), queries[i].raw, status, name, album, uri, source}
	}
	a.printTable([]string{"#", "QUERY", "STATUS", "MATCH", "ALBUM", "URI", "SOURCE"}, rows)
	c := data.Counts
	fmt.Fprintln(a.stdout, a.color.dim(fmt.Sprintf("%d unique, %d ambiguous, %d none, %d deferred",
		c.Unique, c.Ambiguous, c.None, c.Deferred)))
}

// matchLabel is "artists - name" for a candidate entity.
func matchLabel(e any) string {
	_, name, artists, _, _ := entityCells(e)
	if artists == "" {
		return name
	}
	return artists + " - " + name
}
