# Using spindle

spindle keeps the user's Spotify library in a local SQLite database,
records your judgments about the music, and changes playlists only through plan files the user reviews. spindle supplies
data and safe actions; you supply the judgment. `spindle help agents` prints
this file.

## Ask the user first

- `spindle plan apply`: only after the user has seen the `plan check` diff
  and agreed. If the plan changes afterwards, check again and show the new
  diff.
- `spindle playlist manage`: it opts a playlist in to changes; ask for each
  playlist by name.
- `spindle vocab add`, `vocab rename`, `vocab rm`: they change the tags
  every judgment uses. Aliases (`vocab alias`) are yours to add; mention
  them.
- `spindle job enable`, `job run` (except with `--dry-run`), `job rm`
  and `spindle tick`: an enabled job changes playlists on its own from then
  on. Show the user what `job add` printed (what a run would do now) and
  ask before enabling. `job add` itself saves the job disabled.
- Anything that passes `--force`, logs in or out (`auth`), sets keys
  (`config`), or installs the hourly job (`schedule`). Only the user can run
  `spindle auth login` and add keys; tell them the command (in Claude Code
  they can type `! spindle auth login`).
- `spindle account use`: it changes the account every later command uses,
  for everyone on this computer login. Pass `--account` instead.
- `spindle account rename`: it moves an account's folders and, on macOS,
  reinstalls its hourly job; on Linux its output has a `fix` that updates
  the crontab line, which also needs the user's OK.

Never edit spindle's database or config files directly.

## Ground rules

- Start a session with `spindle account ls`, `spindle sync status` (is the
  data fresh?) and `spindle profile` (the user's taste in markdown,
  including their recent notes under "Your notes"). Run `spindle sync` if the last sync is more than a day old and the
  user wants current data. The first sync of a large library can take
  several minutes: run it in the background or with a long timeout, or ask
  the user to run it.
- Accounts: each Spotify user has their own spindle account (login,
  database, judgments, playlists, plans, jobs, scheduled job). When
  `spindle account ls` lists more than one, ask whose library you are
  working on unless the user said, and pass `--account <name>` on every
  command: your shell does not keep `SPINDLE_ACCOUNT` between calls, and the
  saved account (`account use`) can change under you. With several accounts
  and nothing choosing one, commands exit 3 with the accounts as
  `candidates`. Fixes in errors already name the account. Never move tags,
  notes or plans from one account to another without the user's OK.
- The first command after upgrading from a spindle without accounts moves
  the old files into the `default` account and prints one line on stderr
  saying what moved. If it refuses because a file exists in both places,
  relay the error and its `fix` (which sets the old file aside) and ask.
- Write the command first and its flags after it:
  `spindle plan check plans/x.json --json`. spindle refuses flags placed
  before the command name.
- Pass `--json` when you parse output; show the user tables. Lists return
  `{items, total, shown, hint}` with 20 rows by default: when `shown` is less
  than `total`, narrow the query as `hint` says before reaching for
  `--limit 0`. A `spindle sql` query that ends in its own `LIMIT` gets every
  row it asks for.
- Errors go to stderr. With `--json` they are
  `{error, fix, note, candidates, suggestions, problems, exit_code}`.
  `candidates` lists what an ambiguous name matched (pick by ID);
  `suggestions` maps unknown tags to close vocabulary tags; `problems` lists
  every bad item of a refused batch or plan. `fix` is the command that
  resolves the error: run it or adapt it rather than guessing, unless it
  needs the user's OK (see above). Then relay the error, note and fix to the
  user and ask.
- Exit codes: 1 error; 2 usage (bad arguments, an invalid plan or batch);
  3 not found or ambiguous, or no database yet (`spindle sync`); 4 login or
  configuration needed, the account is not allowed, or the login is for
  another Spotify user than the account's library (the note says which, and
  which account that user has);
  69 unsupported on this platform; 75 try again later: Spotify asked spindle
  to back off (the error says until when; a rate limit pauses every Spotify
  command, a used-up quota only what uses that quota bucket: playlists,
  library, plays, top or catalog), another sync or apply is running, or `plan check` found Spotify still
  showing a playlist as it was before the last apply (check again in a
  minute). On 75, do not retry at once and do not pass `--force`; tell the
  user what to wait for.
- Spotify's quota is small (per developer account, over a rolling 24 hours,
  in buckets: playlists, library, plays, top, catalog) and shared by every
  command. Read what the database already holds (`sql`, `show`) before
  anything that calls Spotify, and put many changes in one plan: apply
  reads and sends them in batches. Avoid `sync --full`, which re-reads
  every playlist. These are local and
  free: `account ls`, `profile`, `show`, `find`, `top`, `tag ls`, `sql`,
  `schema`, `vocab`, `playlist ls`, `plan log`, `audit`, `job status`. These call
  Spotify: `sync`, `tick`, `auth status`, `resolve` (for tracks not in the
  library), `plan check`, `plan apply`, `undo`, `job add`, `job run`.
- Judgments (tags and notes) are append-only history. Give every tag change
  a specific reason with its source: the album or era, the playlists the
  track sits in, the user's own words, or what is widely known about the
  recording ("trip-hop from Mezzanine; known for its brushed drums"). Never claim to have listened. With no source, skip the subject.
- Keep plan files in the account's plans folder,
  `~/.local/share/spindle/accounts/<name>/plans/` (`spindle config --json`
  gives it as `paths.plans`; create it), with a new name for each change;
  never overwrite a plan the user has not applied.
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
   Add an artist word only when `total` is more than `shown`.
2. A row with `"exact": true` is exactly what was asked for: its title, or
   an artist and the title ("Bonobo - Kerala"), not another version such as
   "Kerala (Live)". Exact rows come first. Otherwise check `artists[].name`
   (credit order) against the artist you meant; a track row also has
   `album: {id, name}`. Do not parse `detail`: it joins names with ", ", so
   "Tyler, The Creator" reads as two artists.
3. Take `uri` from the matching row.

`spindle resolve` also checks the library first, but calls Spotify search
whenever that misses, spending catalog quota. Use it last, for tracks the
library does not have, once web search has pinned down the artist and title.
Its matches carry `artists` and `album` in the same shape as `find`.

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
   (`spindle tick`) syncs, then runs due scheduled jobs. It reads plays
   every time; saved items and playlists are re-read at most every 12
   hours (`sync --only playlists` reads them now).
   - macOS: `spindle schedule install`; `spindle schedule status` shows the
     last run.
   - Linux: `spindle schedule install` exits 69 with a `fix` that adds an
     hourly crontab line for the account (replacing its earlier line,
     including the one versions before accounts gave); run it once the
     user agrees. `spindle schedule
     status` shows that line and the log but not whether cron has it or how
     runs went: check `spindle sync status` and the log. `spindle schedule
     uninstall` exits 69 too, with a `fix` that removes the line.

   A stale sync with the job installed usually means an expired login.

## Playbook: add another person

Two people on one computer login each get an account; the first setup is
usually the `default` account (`spindle account rename default <name>`
renames it, with the user's OK).

1. The app owner adds the new person (name and Spotify email) under User
   Management in the Spotify app's dashboard: development-mode apps serve
   only listed users. The client ID set with `spindle config set` is shared
   by every account; one account can have its own
   (`spindle config set client_id <id> --account <name>`).
2. Pick a short lowercase name and have that person run
   `spindle auth login --account <name>` while logged in to Spotify as
   themselves in the browser (it creates the account). spindle refuses a
   login for a user whose library another account's database already holds.
3. `spindle sync --account <name>` (see the ground rules on time), then
   offer their own hourly job: `spindle schedule install --account <name>`
   (on Linux, its `fix` adds a crontab line for that account only).
4. `spindle account ls` shows each account, who it belongs to and where its
   client ID comes from.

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
   `spindle resolve "Artist - Title" --json`. Use `exact` matches; check
   `close` ones (another version) and `weak` ones with the user, or drop
   them.
4. Sequence the tracks: open gently, build along the energy arc, avoid two
   tracks by the same artist in a row unless the brief wants it.
5. Write the plan file:

   ```json
   {
     "description": "Thursday dinner: warm, unhurried, a lift near the end",
     "ops": [
       {"op": "create", "name": "Thursday Dinner", "description": "warm and unhurried",
        "tracks": ["spotify:track:...", "spotify:track:..."]}
     ]
   }
   ```

   To add to an existing playlist instead, ask to opt it in, then use
   `{"op": "add", "playlist": "<ID or exact name>", "tracks": [...]}`;
   `"position": 0` puts them first. `add` refuses tracks already there
   unless `"allow_duplicates": true`. `spindle plan check --help` lists
   every op.
6. `spindle plan check <file> --limit 0` (`--limit 0` lists every added and
   removed track). If it is refused, read `problems` (run it with `--json`),
   fix every one and check again. Show the user the diff with a line on why
   each track is there.
7. After the user agrees: `spindle plan apply <file>`. If it stops (exit 75,
   an error or an interrupt), the same command resumes it safely, after any
   back-off ends; `spindle plan log --applies` lists stopped applies. Pass
   `--resend-create` only when the user has confirmed in Spotify that the
   playlist was not created.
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
5. `spindle plan check <file> --limit 0`, show the diff, and
   `spindle plan apply <file>` after the user agrees (resume as in Build a
   playlist).

## Playbook: scheduled jobs

For a change the user wants repeated ("copy new tracks from mesa into
section", "keep Inbox to the last 30 days"), write a job instead of a plan.
Each step is a plan op (`add`, `remove` or `set`) whose tracks come from a
read-only SQL query; `spindle job add --help` shows the format.

1. Pin down the rule with the user: source, target, how often, and what
   should happen to tracks they remove by hand (an `add` step never adds a
   track it added before, so removals stick).
2. Try the query with `spindle sql` until it returns the right tracks in a
   `uri` column. Put playlists in `params` (`"mesa": "playlist:mesa"`, used
   as `:mesa`) rather than pasting IDs. The target must be managed (ask, as
   in Reorganise playlists).
3. Write the job file in the account's jobs folder,
   `~/.local/share/spindle/accounts/<name>/jobs/` (create it). Pick
   `every`: `"sync"` runs after every scheduled sync and costs nothing when
   nothing changed; playlists are re-read at most every 12 hours anyway.
   Set `limits` near the largest change one run should make.
4. `spindle job add <file>`: it shows what a run would do now and saves
   the job disabled. Show the user, and once they agree,
   `spindle job enable <name>`. A large first run can be done once with
   `spindle job run <name> --ignore-limits` (ask first).
5. Later: `spindle job status` lists jobs and their last runs;
   `spindle job status <name>` shows one with its query and recent runs. A
   run over its limits applied nothing and wrote a plan to review
   (`review_file`): show it with `spindle plan check <file>`, then ask
   whether to apply it or run the job with `--ignore-limits`. A paused job
   failed three runs in a row: fix the cause (its `last_message` and `fix`
   say what), then `spindle job enable <name>`.
6. To change a job, edit the file and `job add` it again: a changed
   definition is disabled until enabled again. Undo a run like any apply:
   `spindle undo --plan <plan ID> -o <file>` (plan IDs are in
   `job status <name>`).

## Undo

`spindle undo <playlist> -o <file>` writes a plan restoring the playlist as
it was before the latest apply that changed it, from the track list that
apply recorded. `spindle undo --plan <apply ID> -o <file>` restores every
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
4. Apply one JSON line per subject, all together (all or nothing), from
   stdin:

   ```sh
   spindle tag apply <<'EOF'
   {"subject": "track:2V5VQK8qLPMZ3eyz5JQHBZ", "add": ["warm", "low", "dinner"], "reason": "downtempo from Con Todo El Mundo; slow tempo, sits in the user's Sunday Slow"}
   EOF
   ```

   If it is refused, fix every item under `problems` and run it again.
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
- Never run a development build against the user's database: opening it
  applies new migrations, and the installed spindle (and the hourly job)
  then refuses the newer schema until it is upgraded. Point a dev build at a
  copy with `XDG_DATA_HOME`, and install from a clean checkout.
- Go 1.26, cobra, `modernc.org/sqlite`. `go build ./...`, `go vet ./...`,
  `go test ./...` must pass; format with gofmt.
- Tests use the fake Spotify server in `internal/fakespotify`. Never call
  live APIs in tests.
- Migrations in `internal/store/migrations` are append-only: add a new
  numbered file; never edit one that has shipped. Document new tables and
  columns in `internal/store/schema.go`.
- Every command takes `--json`; errors carry a `fix` command, and tests
  check that each fix names a real command and that every command the docs
  show parses.
