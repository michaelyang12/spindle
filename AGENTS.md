# Using spindle

spindle keeps the user's Spotify library in a local SQLite database, adds
Last.fm tags and similarity, records your judgments about the music, and
changes playlists only through plan files the user reviews. spindle supplies
data and safe actions; you supply the judgment. `spindle help agents` prints
this file.

## Ground rules

- Start a session with `spindle sync status` (is the data fresh?) and
  `spindle profile` (the user's taste in markdown). Run `spindle sync` if the
  last sync is more than a day old and the user wants current data.
- Pass `--json` when you parse output; show the user tables. Lists return
  `{items, total, shown, hint}` with 20 rows by default: when `shown` is less
  than `total`, narrow the query as `hint` says before reaching for
  `--limit 0`.
- Errors go to stderr. With `--json` they are
  `{error, fix, note, candidates, suggestions, problems, exit_code}`. `fix`
  is a command that resolves the error: run it, or adapt it, rather than
  guessing. `candidates` lists what an ambiguous name matched (pick by ID);
  `suggestions` maps unknown tags to close vocabulary tags; `problems` lists
  every bad item of a refused batch or plan.
- Exit codes: 1 error, 2 usage (bad arguments, an invalid plan or batch),
  3 not found or ambiguous, 4 login or configuration needed, 69 unsupported
  on this platform, 75 Spotify asked spindle to back off.
- Exit 4: only the user can run `spindle auth login` or add keys; tell them
  the command. Exit 75: stop calling Spotify and tell the user when the
  back-off ends. Do not pass `--force` unless the user asks.
- Spotify's quota is small and shared by every command. These are local and
  free: `profile`, `show`, `find`, `top`, `tag ls`, `sql`, `schema`,
  `vocab`, `playlist ls|history`, `plan log`, `audit`. These call Spotify:
  `sync`, `resolve` (for tracks not in the library), `plan check`,
  `plan apply`, `undo`. `similar` and `discover` call Last.fm and cache
  the answers.
- Never change a playlist except through `plan check` then `plan apply`, and
  apply only after the user has seen the check's diff and agreed. Ask before
  `spindle playlist manage`, which opts a playlist in to changes.
- Judgments are append-only history. Give every tag change a specific reason
  (what you heard or read, not "fits the mood"). Ask before changing the
  vocabulary (`vocab add`, `rename`, `rm`).
- `spindle sql` is read-only; `spindle schema` and `spindle schema <table>`
  describe the tables and views. Useful ones: `track_affinity` (how much the
  user likes each track), `current_tags`, `playlist_current`, `artist_tags`
  (Last.fm genres).

Subjects (for `tag`, `note`, `show`) are Spotify URIs or URLs, or
`type:ref` with type track, artist, album or playlist and ref an ID or a
name: `track:"Bonobo - Kerala"`, `artist:Khruangbin`. Prefer IDs once you
have them.

## Playbook: build a playlist

1. Pin down the brief with the user: context (dinner, focus, a run), mood,
   energy arc, length, and how much should be new to them.
2. Gather candidates from the library:
   - tagged tracks: `spindle tag ls dinner --type track --energy low..mid --sort affinity --json`
   - by artist tags or genre: `spindle sql "SELECT t.id, t.name, a.score FROM tracks t JOIN track_affinity a ON a.track_id = t.id JOIN track_artists ta ON ta.track_id = t.id JOIN artists ar ON ar.id = ta.artist_id JOIN artist_tags g ON g.artist_key = ar.name_key WHERE g.tag = 'soul' AND g.count >= 50 ORDER BY a.score DESC LIMIT 40" --json`
   - favourites: `spindle top tracks --range short --json`, `spindle find <words>`
3. Add new music if wanted (see Discover), then turn every pick into a URI:
   `spindle resolve "Artist - Title" --json`. Use `exact` matches; check
   `close` ones (another version) and `weak` ones with the user, or drop them.
4. Sequence the tracks: open gently, build along the energy arc, avoid two
   tracks by the same artist in a row unless the brief wants it.
5. Write the plan file, for example `plans/<name>.json`:

   ```json
   {
     "description": "Thursday dinner: warm, unhurried, a lift near the end",
     "ops": [
       {"op": "create", "name": "Thursday Dinner", "description": "warm and unhurried",
        "tracks": ["spotify:track:...", "spotify:track:..."]}
     ]
   }
   ```

6. `spindle plan check plans/<name>.json`. Fix every listed problem and check
   again. Show the user the diff with a line on why each track is there.
7. After the user agrees: `spindle plan apply plans/<name>.json`. If it
   stops (exit 75, an error or an interrupt), rerunning the same command
   resumes it safely; `spindle plan log` lists stopped applies. Pass
   `--resend-create` only when the user has confirmed in Spotify that the
   playlist was not created.
8. Record what you learned while choosing: tags with `spindle tag apply`
   (see Tag tracks), and notes such as
   `spindle note playlist:"Thursday Dinner" "built for slow dinners; avoid vocals that compete with talk"`.

## Playbook: reorganise playlists

1. Survey: `spindle playlist ls`, `spindle audit` (duplicates, liked songs
   in no playlist, stale or empty playlists), and
   `spindle show playlist <p> --limit 0 --json` for each playlist involved.
2. Propose the changes to the user and agree on them. Then opt in the
   playlists: `spindle playlist manage <p>...`.
3. Write one plan for the whole change. Ops run in order, each against the
   playlist as the earlier ops left it:
   - `set` makes a playlist exactly the listed entries in that order. It is
     the simplest way to deduplicate (list each track once) or to rebuild a
     playlist; re-added copies get a new added date.
   - `remove` takes out every copy of a track; a track the playlist has more
     than once needs `"all_copies": true`.
   - `reorder` lists every entry exactly once in the new order (duplicates
     once per copy), as the playlist stands after the earlier ops. Start from
     `show playlist --limit 0 --json`; `plan check` names any entry missing
     or extra. Tracks keep their added dates.
   - `rename` takes a new `name`, `description`, or both. Later ops can refer
     to the playlist by its new name.
   - Splitting a playlist: `create` the new one, `add` the tracks, `remove`
     them from the old one.
   - Spotify has no delete; to retire a playlist, rename it (for example with
     an "(archived)" prefix) or empty it, and say so.
4. `spindle plan check`, show the diff, `spindle plan apply` after the user
   agrees.
5. To undo: `spindle undo <p> -o plans/undo.json` writes a plan restoring the
   playlist as it was before the latest apply (or `--to <snapshot>` from
   `spindle playlist history <p>`); `spindle undo --plan <id> -o plans/undo.json`
   restores every playlist one apply changed (IDs from `spindle plan log`).
   Check it, show the user, and apply it like any plan. Re-added tracks get
   a new added date; local files cannot be re-added.

## Playbook: tag tracks

1. Read the vocabulary: `spindle vocab ls --json`. Kinds: `mood` (the
   feeling), `energy` (one per subject, ranked low < mid < high < peak),
   `context` (when to play it), `genre` (broad buckets; Last.fm tags in
   `artist_tags` give the detail). Use the tags that exist; aliases such as
   `chill` resolve to `calm`.
2. Choose subjects, for example the user's most-played untagged tracks:

   ```sh
   spindle sql "SELECT a.track_id, t.name, a.score FROM track_affinity a JOIN tracks t ON t.id = a.track_id WHERE NOT EXISTS (SELECT 1 FROM current_tags c WHERE c.subject_type = 'track' AND c.subject_id = a.track_id) ORDER BY a.score DESC LIMIT 30" --json
   ```

3. Gather evidence for each: `spindle show track <id> --json` (album,
   release date, the playlists it sits in, plays, Last.fm tags, existing
   tags and notes), `spindle show artist <id>`, and
   what you know of the recording. If you are unsure, say so and skip it
   rather than guess. Tags are not inherited, so tagging an artist does not
   tag its tracks.
4. Write one JSON line per subject and apply them together (all or nothing):

   ```sh
   spindle tag apply tags.jsonl
   ```

   ```json
   {"subject": "track:2V5VQK8qLPMZ3eyz5JQHBZ", "add": ["warm", "low", "dinner"], "reason": "soft brushed drums, close-mic vocal, slow tempo"}
   ```

   If it is refused, fix every item under `problems` and run it again.
5. When the vocabulary lacks a word: prefer `spindle vocab alias <word> <tag>`
   when it means the same as an existing tag. Propose a new tag to the user,
   and add it (`spindle vocab add <tag> --kind <kind> --description "..."`)
   only when they agree.
6. Check the result: `spindle tag ls <tag> --type track`, and
   `spindle profile` for coverage.

## Playbook: discover

1. Find candidates the user does not have yet:
   - `spindle discover --json`: artists similar to their top artists,
     already filtering out the library. `because` lists the seeds behind each
     candidate; `lastfm_tags` gives its genres.
   - `spindle discover --seed "Artist" --seed "Other Artist"` to steer;
     `spindle discover --tracks --seed "Artist - Title"` for tracks.
   - `spindle similar artist <name> --new` around one artist.
2. Filter against the brief using the Last.fm tags and what the user's
   profile says they like or avoid. Present a short list, each with the
   seeds it came from and why it fits.
3. To hear them, pick a track or two per artist, `spindle resolve` them to
   URIs, and build a playlist (see Build a playlist), for example
   "Discoveries - December".
4. Record the user's reactions as notes (`spindle note artist:<name> "..."`)
   so later sessions remember them. spindle cannot like or follow on
   Spotify; the user does that in the app.

## Working on spindle itself

- Go 1.26, cobra, `modernc.org/sqlite`. `go build ./...`, `go vet ./...`,
  `go test ./...` must pass; format with gofmt.
- Tests use the fake Spotify server in `internal/fakespotify` and httptest
  fakes for Last.fm. Never call live APIs in tests.
- Migrations in `internal/store/migrations` are append-only: add a new
  numbered file; never edit one that has shipped. Document new tables and
  columns in `internal/store/schema.go`.
- Every command takes `--json`; errors carry a `fix` command, and tests
  check that each fix names a real command.
