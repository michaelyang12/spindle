# Using spindle

spindle keeps the user's Spotify library in a local SQLite database,
records your judgments about the music, and changes playlists only through plan files the user reviews. spindle supplies
data and safe actions; you supply the judgment. `spindle help agents` prints
this file.

Its machine interface is a versioned contract (2.0): JSON Schemas for every
output, input and error, a manifest of every command, and stated
guarantees. `spindle contract --json` prints the manifest (commands, flags,
effects, which commands need the user's OK, error codes, exit codes);
`spindle contract schema <name>` prints one schema. The prose is in
`docs/contract/` (README.md first). Code against those, not against this
file's examples.

## Ask the user first

- `spindle plan apply`: only after the user has seen the `plan check` diff
  and agreed. If the plan changes afterwards, check again and show the new
  diff.
- `spindle playlist manage`: it opts a playlist in to changes; ask for each
  playlist by name.
- `spindle vocab add`, `vocab rename`, `vocab rm`: they change the tags
  every judgment uses. Aliases (`vocab alias`) are yours to add; mention
  them.
- Anything that passes `--force` or `--overwrite`, logs in or out
  (`auth`), sets keys (`config`), installs the hourly job (`schedule`), or
  migrates the database (`migrate`: older spindles then refuse it). The
  manifest marks these `requires_confirmation`. Only the user can run
  `spindle auth login` and add keys; tell them the command (in Claude Code
  they can type `! spindle auth login`).

Never edit spindle's database or config files directly.

## Ground rules

- Start a session with `spindle sync status` (is the data fresh?) and
  `spindle profile` (the user's taste in markdown, including their recent
  notes under "Your notes"). Run `spindle sync` if the last sync is more than a day old and the
  user wants current data. The first sync of a large library can take
  several minutes: run it in the background or with a long timeout, or ask
  the user to run it.
- Write the command first and its flags after it:
  `spindle plan check plans/x.json --json`. spindle refuses flags placed
  before the command name.
- Pass `--json` when you parse output; show the user tables. Every result
  is one document on stdout: `{schema, contract, meta, data}`, where
  `schema` names its JSON Schema and `meta` holds `as_of` and, for synced
  data, `freshness`. Lists are `{items, total, limit, offset, next_offset,
  order}` with 20 items by default: when `next_offset` is not null there is
  more; narrow the query, or page with `--offset`, before reaching for
  `--limit 0`. A `spindle sql` query that ends in its own `LIMIT` gets every
  row it asks for (`limit` is null).
- Errors are one document on stderr (`urn:spindle:error:2`): `{error: {code,
  exit_code, message, details, retry, match, problems, actions, partial}}`.
  Branch on `code` (docs/contract/errors.md lists them), never on the
  message. `match` lists what an ambiguous or unknown name matched (pick by
  ID); `problems` lists every bad item of a refused batch or plan, each
  located by line or argument and JSON Pointer. `actions` are what resolves
  the error, as argv: run or adapt one rather than guessing, unless its
  `requires_confirmation` is true or its kind is `user_only` (see above).
  Then relay the message and the action to the user and ask. `partial` is
  the work done before a failure, in the command's own result schema.
- Exit codes come from `code` alone: 1 internal; 2 usage or invalid input
  (bad arguments, an invalid plan or batch); 3 not found or ambiguous, or no
  database yet (`spindle sync`); 4 login or configuration needed, or the
  account is not allowed; 5 conflict with state (the plan changed since its
  check, an output file exists, a playlist is not managed); 6 version skew
  (`db_migration_required`: ask the user before `spindle migrate`;
  `db_schema_newer`: upgrade spindle); 69 unsupported on this platform;
  75 try again later; 130 interrupted. On 75, `error.retry` says when
  (`not_before`) and why: Spotify asked spindle to back off (a rate limit
  pauses every Spotify command, a used-up quota only what uses that quota
  bucket: playlists, library, plays, top or catalog), another sync or apply
  holds the lock (`details.holder` says which), or Spotify still shows a
  playlist as it was before the last apply. Do not retry before
  `not_before` and do not pass `--force`; tell the user what to wait for.
- Time-dependent results (affinity decay, 7- and 30-day windows, stale and
  due times) take `--as-of <RFC 3339 time>`; pass the same value to every
  page of one listing.
- Spotify's quota is small (per developer account, over a rolling 24 hours,
  in buckets: playlists, library, plays, top, catalog) and shared by every
  command. Read what the database already holds (`sql`, `show`) before
  anything that calls Spotify, and put many changes in one plan: apply
  reads and sends them in batches. Avoid `sync --full`, which re-reads
  every playlist. These are local and
  free: `profile`, `show`, `find`, `top`, `tag ls`, `sql`, `schema`,
  `vocab`, `playlist ls`, `plan log`, `audit`. These call Spotify:
  `sync`, `auth status`, `resolve` (for tracks not in the library),
  `plan check`, `plan apply`, `undo`.
- Judgments (tags and notes) are append-only history. Give every tag change
  a specific reason with its source: the album or era, the playlists the
  track sits in, the user's own words, or what is widely known about the
  recording ("trip-hop from Mezzanine; known for its brushed drums"). Never claim to have listened. With no source, skip the subject.
- Keep plan files in one folder outside the user's projects, such as
  `~/.local/share/spindle/plans/` (create it), with a new name for each
  change; never overwrite a plan the user has not applied. `undo -o` and
  `export -o` refuse an existing file unless `--overwrite`.
- `spindle sql` is read-only; `spindle schema` and `spindle schema <table>`
  describe the tables and views. Useful ones: `track_affinity` (how much the
  user likes each track), `current_tags` (genre tags on artists are
  the user's genres), `playlist_current`, `judgments` (tags and notes, with
  reasons).

Subjects (for `tag`, `note` and `show`) are Spotify URIs or URLs, or
`type:ref` with type track, artist, album or playlist and ref an ID or a
name: `track:"Bonobo - Kerala"`, `artist:Khruangbin`. Prefer IDs once you
have them. Only what is in the local library can be tagged, noted or shown.

"Managed" playlists are the ones the user opted in to changes; plan ops can
name only those, or playlists the plan creates.

## Finding a track in the library

`spindle find` is the entry point for library lookups: it is local and
never calls Spotify.

1. Search with title words: `spindle find "texas sun" --type track --json`.
   `data` is a match result (docs/contract/matching.md). Add an artist word
   only when `data.candidates.next_offset` is not null.
2. `data.status` is `unique` when one candidate is what was asked for (its
   title, or an artist and the title, "Bonobo - Kerala"; `edition` when only
   a "Remastered"-style suffix differs), and `data.top` is that candidate.
   `ambiguous` means several are; `none` means no candidate is (weaker
   `version` matches such as "Kerala (Live)", or word matches, may still be
   listed). Check `entity.artists[].name` (credit order) against the artist
   you meant; a track also has `album`.
3. Take `entity.uri` from the candidate you chose.

`spindle resolve` also checks the library first, but calls Spotify search
whenever that misses, spending catalog quota. Use it last, for tracks the
library does not have, once web search has pinned down the artist and title.
Pass several at once as JSON Lines on stdin, one per line:
`{"artists": ["Khruangbin"], "title": "Texas Sun", "why": "..."}`. Each
result has a `status` and a match result in the same shape as `find`; a
`deferred` result (back-off, quota) carries `retry`.

## Playbook: set up

1. `spindle sync status` exits 3 when there is no database, and `sync`
   exits 4 until spindle is configured. Walk the user through it:
   - a Spotify app at https://developer.spotify.com/dashboard (Web API,
     redirect URI `http://127.0.0.1:8765/callback`; the owner needs
     Premium), then `spindle config set client_id <client ID>`;
   - `spindle auth login` (they run it; it opens a browser).
2. Run the first `spindle sync` (see the ground rules on time), then
   `spindle profile`.
3. Offer the hourly job so plays are recorded: Spotify only shows the last
   50 plays, so history kept by spindle starts at the first sync. Each run
   reads plays; saved items and playlists are re-read at most every 12
   hours (`sync --only playlists` reads them now).
   - macOS: `spindle schedule install`; `spindle schedule status` shows the
     last run.
   - Linux: `spindle schedule install` exits 69 (`unsupported_platform`)
     with an `external` action whose `shell` adds the hourly crontab line;
     run it once the user agrees. `spindle schedule status` shows that line
     (`crontab_line`) and the log but not whether cron has it or how runs
     went: check `spindle sync status` and the log. `spindle schedule
     uninstall` exits 69 too, with an action that removes the line.

   The job runs `spindle sync --quiet --backup --skip-if-locked`, which
   skips a run while another sync or apply holds the lock.

   A stale sync with the job installed usually means an expired login.

## Playbook: describe their taste

1. `spindle profile` first. For detail: `spindle top artists --range short`
   (also `medium`, `long`), `spindle top tracks`, `spindle top tags`.
2. Name your source and period. `top` is Spotify's own ranking (about 4
   weeks, 6 months, a year). Plays only cover what spindle has seen since
   its first sync. Affinity (`track_affinity`, `spindle schema
   track_affinity`) is spindle's blend of likes, plays, top ranks and
   playlists, not a play count.

## Playbook: build a playlist

1. Pin down the brief with the user: context (dinner, focus, a run), mood,
   energy arc, length, and how much should be new to them.
2. Gather candidates from the library:
   - tagged tracks: `spindle tag ls dinner --type track --energy low..mid --sort affinity --json`
   - by artist genre: `spindle sql "SELECT DISTINCT t.id, t.name, a.score FROM tracks t JOIN track_affinity a ON a.track_id = t.id JOIN track_artists ta ON ta.track_id = t.id AND ta.position = 0 JOIN current_tags g ON g.subject_type = 'artist' AND g.subject_id = ta.artist_id WHERE g.tag = 'soul' ORDER BY a.score DESC LIMIT 40" --json`
   - favourites: `spindle top tracks --range short --json`, `spindle find <words> --json`
   Library picks carry their `uri` (or an ID: `spotify:track:<id>`).
3. Add new music if wanted (see Discover) and turn each new pick into a URI:
   `spindle resolve "Artist - Title" --json`. Use `unique` results; check
   `ambiguous` ones, and `none` ones whose candidates are another version
   (`match_type` `version`), with the user, or drop them.
4. Sequence the tracks: open gently, build along the energy arc, avoid two
   tracks by the same artist in a row unless the brief wants it.
5. Write the plan file:

   ```json
   {
     "version": 1,
     "description": "Thursday dinner: warm, unhurried, a lift near the end",
     "ops": [
       {"op": "create", "name": "Thursday Dinner", "description": "warm and unhurried",
        "why": "the user asked for a slow dinner playlist",
        "tracks": ["spotify:track:...", {"uri": "spotify:track:...", "why": "downtempo opener"}]}
     ]
   }
   ```

   To add to an existing playlist instead, ask to opt it in, then use
   `{"op": "add", "playlist": "<ID or exact name>", "tracks": [...]}`;
   `"position": 0` puts them first. `add` refuses tracks already there
   unless `"allow_duplicates": true`. `spindle plan check --help` lists
   every op.
   The format is `urn:spindle:plan:1` (docs/contract/inputs.md); always
   write `"version": 1`. Give each op, or each track, a `"why"`: plan check
   echoes it in the diff, so the rationale travels with the plan.
6. `spindle plan check <file> --json`. The diff is complete (no paging);
   note `data.check_id`. If it is refused, read `problems` (each located by
   JSON Pointer and line), fix every one and check again. Show the user the
   diff with a line on why each track is there.
7. After the user agrees: `spindle plan apply <file> --check-id <check_id>`.
   It runs exactly the check the user saw, and refuses with exit 5 if the
   file changed (`check_mismatch`), the plan was checked again
   (`check_superseded`), the check is over 30 days old (`check_expired`), or
   a playlist changed in Spotify since. Applying an applied check again
   exits 0 with `outcome: "already_applied"` and changes nothing. If an
   apply stops (exit 75, an error or an interrupt), the same command
   resumes it safely after any back-off ends; `spindle plan log --applies`
   lists stopped applies with their `resume` argv. Pass `--resend-create`
   only when the user has confirmed in Spotify that the playlist was not
   created.
8. Record what you learned: tags with `spindle tag apply` (see Tag tracks),
   and notes such as
   `spindle note playlist:"Thursday Dinner" "built for slow dinners; avoid vocals that compete with talk"`.
9. "Undo that": see Undo below. Undoing a create deletes the playlist.

## Playbook: reorganise playlists

1. Survey: `spindle playlist ls`, `spindle audit` (duplicates, liked songs
   in no playlist, stale or empty playlists), and
   `spindle show playlist <p> --limit 0 --json` for each playlist involved.
2. Propose the changes and agree on them, then ask to opt in each playlist
   involved: `spindle playlist manage <p>...`.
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
   - Splitting a playlist: `create` the new one with its tracks, then
     `remove` them from the old one.
   - `delete` retires playlists: they leave the user's library, as deleting
     them in the app does, and keep their visibility. Put every playlist to
     delete in one op, `{"op": "delete", "playlists": ["<ID>", ...]}` (or
     `"playlist"` for one): apply sends 40 to a request. Spotify keeps them,
     so `restore` (by ID), `spindle undo`, or Recover playlists in the user's
     Spotify account settings (90 days) bring them back. Before deleting,
     check that tracks the user wants to keep are in another playlist
     (`spindle sql` over playlist_current).
4. Acting on `audit`: duplicates in one playlist go with a `set` op; for the
   same song from different releases, ask which version to keep. Liked songs
   in no playlist: offer to add them to a playlist or build one from them.
5. `spindle plan check <file>`, show the diff, and
   `spindle plan apply <file> --check-id <check_id>` after the user agrees
   (resume as in Build a playlist).

## Undo

`spindle undo <playlist> -o <file>` (a new file; `--overwrite` replaces one,
with the user's OK) writes a plan restoring the playlist as
it was before the latest apply that changed it, from the track list that
apply recorded. `spindle undo --apply <apply ID> -o <file>` restores every
playlist one apply changed; apply IDs come from `spindle plan log --applies`.
When later applies changed the same playlists, their changes are undone too
and the output lists them (`later_applies`): tell the user. Only spindle's
own applies can be undone, not edits made in the Spotify app. Check the
plan, show the user, and apply it like any other. Re-added tracks get a new added date, local files cannot be
re-added; a playlist the apply created is deleted, and one it deleted is
restored first.

## Playbook: tag tracks

1. Read the vocabulary: `spindle vocab ls --json`. Kinds: `mood` (the
   feeling), `energy` (one per subject, ranked low < mid < high < peak),
   `context` (when to play it), `genre` (broad buckets). Spotify returns no genres in development
   mode, so genre tags on artists are where `profile` and `top tags` get
   genres: tagging the user's top artists with genres pays off first. Use
   the tags that exist; aliases such as
   `chill` resolve to `calm`.
2. Choose subjects, for example the user's best-loved untagged tracks
   (highest affinity):

   ```sh
   spindle sql "SELECT a.track_id, t.name, a.score FROM track_affinity a JOIN tracks t ON t.id = a.track_id WHERE NOT EXISTS (SELECT 1 FROM current_tags c WHERE c.subject_type = 'track' AND c.subject_id = a.track_id) ORDER BY a.score DESC LIMIT 30" --json
   ```

3. Gather evidence for each: `spindle show track:<id> --json` (album,
   release date, the playlists it sits in, plays, existing tags and
   notes), `spindle show artist:<id>`, and what is known about the
   recording. If you are unsure, say so and skip it rather than guess. Tags
   are not inherited, so tagging an artist does not tag its tracks.
4. Apply one JSON line per subject (`urn:spindle:tag-apply-line:1`), all
   together (all or nothing), from stdin or a file:

   ```sh
   spindle tag apply <<'EOF'
   {"subject": "track:2V5VQK8qLPMZ3eyz5JQHBZ", "add": ["warm", "low", "dinner"], "reason": "downtempo from Con Todo El Mundo; slow tempo, sits in the user's Sunday Slow"}
   EOF
   ```

   A subject is a string as above, `{"uri": ...}` or `{"type", "id"}`. If
   it is refused, fix every item under `problems` (located by line and
   JSON Pointer) and run it again. The result lists every tag of every
   subject with its status: `recorded`, `already_tagged` or `not_tagged`.
5. When the vocabulary lacks a word: prefer `spindle vocab alias <word> <tag>`
   when it means the same as an existing tag. Propose a new tag to the user,
   and add it (`spindle vocab add <tag> --kind <kind> --description "..."`)
   only when they agree.
6. Check the result: `spindle tag ls <tag> --type track`, and
   `spindle profile` for coverage.

## Playbook: discover

spindle has no recommendation source (Spotify closed its recommendation and
related-artist endpoints to new apps), so you choose the candidates.

1. Start from their taste: `spindle profile` (including "Your notes"),
   `spindle top artists --range short` and the brief. Then find artists and
   tracks they do not have yet from what you know and from web search
   (year-end lists, labels, collaborators of their favourites). Check each
   artist against the library with `spindle find <artist> --type artist
   --json` and drop the ones they already have.
2. Present a short list, each with the artists in their library it connects
   to, why it fits, and where you found it.
3. To hear them, pick a track or two per artist, confirm the exact artist
   and title, `spindle resolve` them to URIs (see Finding a track in the
   library), and build a playlist (see Build a playlist), for example
   "Discoveries - December".
4. Record the user's reactions as notes once the artist is in the library
   (after that playlist is applied and synced):
   `spindle note artist:<name> "..."`. Until then, keep them in the
   conversation and say they are not stored. spindle cannot like or follow
   on Spotify; the user does that in the app.

## Working on spindle itself

- When changing spindle's code, test with `go test` and the fakes; do not
  run spindle against the user's real Spotify account unless they ask.
- Never run a development build against the user's database: `sync` and
  `migrate` apply new migrations, after which the installed spindle (and
  the hourly job) refuses the newer schema until it is upgraded. Point a dev
  build at a copy with `XDG_DATA_HOME` and `XDG_CONFIG_HOME`, and install
  from a clean checkout.
- Go 1.26, cobra, `modernc.org/sqlite`. `go build ./...`, `go vet ./...`,
  `go test ./...` must pass; format with gofmt.
- Tests use the fake Spotify server in `internal/fakespotify`. Never call
  live APIs in tests.
- Migrations in `internal/store/migrations` are append-only: add a new
  numbered file; never edit one that has shipped. Document new tables and
  columns in `internal/store/schema.go`.
- The contract is the source of truth: schemas in `schemas/` (embedded,
  JSON Schema 2020-12), the manifest in `internal/contract`, prose in
  `docs/contract/`. A change to an output, input, error code or guarantee
  changes the schema and docs in the same commit; breaking changes bump
  the contract's major version. Tests validate every command's output and
  errors against the schemas, check that each action names a real command,
  and that every command the docs show parses.
