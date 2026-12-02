# spindle

spindle copies your Spotify library into a local SQLite database, adds Last.fm
data, records judgments about your music, and edits opted-in playlists through
reviewed plan files. It is built to be driven by an agent such as Claude: every
command prints a compact table by default and JSON with `--json`.

## Install

```sh
brew install --cask michaelyang12/tap/spindle   # macOS and Linux
go install github.com/michaelyang12/spindle@latest   # Go 1.26 or later
```

spindle is one static binary with no C dependencies; the GitHub release
also has plain archives for macOS and Linux (amd64 and arm64). The binary
is not notarized, so the cask removes the macOS quarantine flag on install.

To uninstall, stop the hourly job first (`spindle schedule uninstall`; on
Linux it prints the crontab command that removes the cron line), then
`brew uninstall --cask spindle`; `brew uninstall --zap --cask spindle` also
deletes the config, token and database.

## Setup

Spotify's Web API only serves development-mode apps to their registered users,
so every spindle user brings their own Spotify app. The app owner needs
Spotify Premium.

1. Create an app at https://developer.spotify.com/dashboard.
   - Redirect URI: `http://127.0.0.1:8765/callback` (Spotify rejects `localhost`;
     use another port with `spindle config set redirect_port <port>`).
   - API: Web API.
2. Copy the app's client ID:

   ```sh
   spindle config set client_id <client ID>
   ```

3. Log in (opens a browser; PKCE, no client secret needed):

   ```sh
   spindle auth login
   ```

4. Add a Last.fm API key. Last.fm supplies genre tags (Spotify returns no
   genres to development-mode apps) and the similar artists and tracks behind
   `similar` and `discover`. Get a free key at
   https://www.last.fm/api/account/create (only the application name is
   required; leave the callback URL empty), then:

   ```sh
   spindle config set lastfm_api_key <API key>
   ```

   The key can also come from the `SPINDLE_LASTFM_API_KEY` environment
   variable. Without a key, sync skips the tags step (`profile` says so),
   and `similar` and `discover` exit 4 naming the fix.

5. Sync:

   ```sh
   spindle sync
   ```

   Each run tags up to 300 artists and tracks through Last.fm (about 5
   requests a second). For a faster first backfill of a large library, run
   `spindle sync --only tags --tag-lookups 2000` once; the tags step needs
   no Spotify login and runs even while Spotify asks spindle to back off.

6. Keep it current (macOS): an hourly launchd job runs
   `spindle sync --quiet --backup`. Spotify only exposes your last 50 plays,
   so play history depends on syncing regularly. Each run reads plays (one
   request); saved items and playlists are re-read at most every 12 hours,
   top items every 20, to spare the quota. `--only <step>` or `--full` runs
   a step now.

   ```sh
   spindle schedule install
   spindle sync status
   ```

   On Linux, `spindle schedule install` exits with code 69 and prints the
   equivalent crontab line (absolute binary path, your XDG variables, output
   appended to `sync.log`) along with a command that adds it.

   The job runs `sync` first thing, writes only timestamped warnings and
   errors to `sync.log` (rotated at 1 MB), and makes one database backup a
   day, even when the Spotify login has expired.

## Using with Claude

spindle is designed to be driven by an agent. `AGENTS.md` holds the rules
(what to ask the user first) and the playbooks (set up, describe your taste,
build and reorganise playlists, undo, tag tracks, discover); the binary
carries the same text, without the section for contributors:

```sh
spindle help agents
```

To make it a Claude Code skill available in every project:

```sh
mkdir -p ~/.claude/skills/spindle
spindle help skill > ~/.claude/skills/spindle/SKILL.md
```

To let Claude run spindle without prompting, except for the commands that
change Spotify or spindle's setup, add this to `~/.claude/settings.json`
(merge it with what is there):

```json
{
  "permissions": {
    "allow": ["Bash(spindle:*)"],
    "ask": [
      "Bash(spindle plan apply:*)",
      "Bash(spindle playlist manage:*)",
      "Bash(spindle vocab add:*)",
      "Bash(spindle vocab rename:*)",
      "Bash(spindle vocab rm:*)",
      "Bash(spindle schedule install:*)",
      "Bash(spindle schedule uninstall:*)",
      "Bash(spindle auth logout:*)",
      "Bash(spindle config set:*)",
      "Bash(spindle config unset:*)"
    ]
  }
}
```

These rules match a command by its first words, so spindle refuses flags
written before the command name (putting `--json` before `plan apply`
exits 2 with the corrected command). This repository's `.claude/settings.json` holds the
same rules for sessions inside the repository.

## Reading your library

Everything here reads the local database: no Spotify requests.

```sh
spindle profile                        # markdown taste profile, an agent's starting point
spindle top artists --range short      # short (about 4 weeks), medium (6 months), long (a year)
spindle top tags                       # genres of your top artists, weighted by rank
spindle find khruangbin                # tracks, artists, albums and playlists
spindle show artist Khruangbin
spindle show playlist "Sunday Slow" --limit 0
spindle schema                         # tables and views; spindle schema track_affinity for one
spindle sql "SELECT track_id, score FROM track_affinity ORDER BY score DESC LIMIT 10"
spindle sync status                    # when each sync step last ran
```

`find --json` gives track rows `artists` (`[{id, name}]` in credit order)
and `album` (`{id, name}`), and album rows `artists`; the table shows them
as ARTIST and ALBUM columns. `detail` still joins the names as text for
older readers.

`track_affinity` scores how much each track is yours from likes, playlists,
top-item ranks and recent plays; `spindle schema track_affinity` shows the
weights. `spindle sql` opens the database read-only.

## Discovery

```sh
spindle similar artist khruangbin          # Last.fm similar artists, marked if in your library
spindle similar track "Khruangbin - Maria También"
spindle discover                           # new artists, seeded from your top artists
spindle discover --tracks --seed "Bonobo - Kerala"
spindle resolve "Men I Trust - Show Me How" # library first, then Spotify search, with match quality
```

Last.fm answers are cached in the database (similar lists for 30 days, tags
for 180), so repeating `similar` or `discover` costs no requests; `--refresh`
fetches the similar lists and candidate tags again.

- Names: a library ID, URI or URL, or a name. A name that matches a library
  artist (case and accents aside) uses the library spelling; any other name
  goes to Last.fm as written. IDs only work for what is in your library.
- `discover` score: for each candidate, the sum over seeds of seed weight x
  Last.fm match (0-1), so candidates several seeds point at rank first; it
  has no fixed maximum. Default seeds (your top artists or tracks) are
  weighted by rank; `--seed` values weigh 1. Seeds are never candidates.
  Tags for the shown candidates cost at most 50 Last.fm lookups per run.
- `resolve` quality: `exact` means the title, an artist and version words
  (live, remix, acoustic, ...) all match; `close` means the same title in
  another version, or a query without an artist; `weak` means only Spotify's
  ranking. Library tracks need no request; anything else costs one or two
  Spotify searches per query, uncached, at most 50 queries per run.
  Like `sync`, it respects a recorded rate-limit back-off (`--force` to
  override).

## Judgments

Tags come from a fixed vocabulary of moods (the feeling), energy levels (the
intensity, ranked low < mid < high < peak, one per subject), contexts (when
to play it) and genres (broad buckets; Last.fm tags give the detail).
Aliases such as `chill` map to `calm`. Every tag added or removed is kept as
an append-only judgment with its reason; notes are kept the same way.

```sh
spindle vocab ls                            # the vocabulary, aliases and usage
spindle tag add track:"Khruangbin - Maria También" warm mid dinner --reason "unhurried groove"
spindle tag add artist:Bonobo artist:Tycho electronic --reason "downtempo electronic"
spindle tag rm spotify:track:6Ga9n1uOhK1T1F1oTeNFMw dinner --reason "too sparse"
spindle tag apply judgments.jsonl           # per-subject changes, all or nothing
spindle tag ls workout --energy high..peak --not sleep --sort affinity
spindle note artist:Khruangbin artist:Bonobo "best as a late-night backdrop"
spindle vocab add bittersweet --kind mood   # or: spindle vocab alias groovy funk
spindle vocab rename euphoric playful --reason "too close to tell apart"
spindle export -o judgments.yaml            # vocabulary and full history
```

- Subjects are Spotify URIs or URLs, or `type:ref` (track, artist, album,
  playlist; ref is an ID or a name, "artist - title" for tracks and albums).
  Subjects come first, then tags. `-` reads subjects from stdin, one per
  line, for example `spindle sql --raw "SELECT 'track:' || id FROM ..." |
  spindle tag add - focus --reason "..."`.
- `tag apply` reads JSON lines such as
  `{"subject": "track:Bonobo - Kerala", "add": ["dreamy"], "remove": ["party"], "reason": "hazy"}`;
  if any line is bad, every problem is reported and nothing is recorded.
- Unknown tags are refused with suggestions (`suggestions` in `--json`
  errors); the error names `vocab alias` and `vocab add`. Add tags only when
  the vocabulary really lacks one.
- Tags are not inherited: an artist tagged `funk` does not make its tracks
  `funk`. `spindle schema current_tags` shows the SQL for that.
- Tag names use letters, digits, spaces, `&` and `'`; `-` and `_` read as
  spaces (`late-night` is `late night`). Quote multi-word tags and `r&b` in
  the shell.
- `vocab rename` re-tags every subject (with judgments) and keeps the old
  name resolving: as an alias when the tag was never used (`vocab unalias`
  frees the name), otherwise as a retired tag. `vocab rm` deletes a tag never
  used, or removes a used one from its subjects and retires it. `vocab add`
  revives a retired name (same kind); `vocab ls --retired` lists them.
  History is never rewritten.
- Batches (several subjects, stdin, `tag apply`) are all or nothing; with
  `--json` a refused batch lists every bad item under `problems`, with its
  candidates and tag suggestions.

The seed vocabulary is a starting proposal:

| Kind | Tags |
| --- | --- |
| energy | low, mid, high, peak |
| mood | calm, warm, melancholy, euphoric, dark, dreamy, playful, tense, romantic, nostalgic |
| context | focus, workout, commute, party, dinner, morning, late night, sleep, road trip |
| genre | soul, funk, jazz, hip hop, r&b, electronic, ambient, house, rock, indie, folk, pop, classical, latin, psychedelic |

Seed aliases: chill, relaxing, mellow, relaxed (calm); sad (melancholy);
happy (euphoric); study, work (focus); gym, running (workout); night (late
night); hiphop, rap (hip hop); rnb (r&b); electronica (electronic); medium
(mid); upbeat, energetic (high); intense (peak).

## Playlist changes

spindle changes only playlists you opt in to, and only through a plan file
you review first. It stores each playlist's current contents; every plan
apply records the playlists as they were before it, so spindle's own
changes can be undone (with the limits below). Edits made in the Spotify
app are synced but not undoable.

```sh
spindle playlist ls                         # your own playlists
spindle playlist manage "Sunday Slow"       # opt in (unmanage opts out)
spindle plan check plans/sunday.json        # validate, refresh, show the diff
spindle plan apply plans/sunday.json        # run exactly what check showed
spindle plan log                            # checks and applies, with their status
spindle undo "Sunday Slow" -o undo.json     # a plan restoring it to before the latest apply
spindle undo --plan 7 -o undo.json          # ... every playlist apply 7 changed
spindle audit                               # duplicates, unplaylisted likes, stale playlists
```

A plan is JSON with ops run in order:

```json
{
  "description": "Sunday reset",
  "ops": [
    {"op": "create", "name": "Late Night Soul", "description": "slow, warm", "tracks": ["spotify:track:6Ga9n1uOhK1T1F1oTeNFMw"]},
    {"op": "add", "playlist": "Sunday Slow", "tracks": ["spotify:track:..."], "position": 0},
    {"op": "remove", "playlist": "6aWdjOr3Bf3yLeNhHnXmV1", "tracks": ["spotify:track:..."]},
    {"op": "reorder", "playlist": "Sunday Slow", "tracks": ["...every entry, in the new order..."]},
    {"op": "set", "playlist": "Road Trip", "tracks": ["...exactly the entries it should have..."]},
    {"op": "rename", "playlist": "Sunday Slow", "name": "Sunday Morning"}
  ]
}
```

- Playlists are IDs, URIs, URLs, or exact names of managed playlists (or of
  ones an earlier op creates or renames). Tracks are Spotify URIs or
  open.spotify.com URLs; `resolve`, `find --json` and `top tracks --json`
  give them. A plan file of `-` is read from stdin.
- New playlists are private unless `"public": true`, and are managed.
- `add` refuses tracks already in the playlist unless
  `"allow_duplicates": true`. `remove` takes out every copy of a track
  (Spotify removes by URI), so a track the playlist has twice needs
  `"all_copies": true`. `reorder` must list every entry once and moves
  ranges, so each track keeps its added date. `set` makes a playlist exactly
  the listed entries (remove, append, reorder); listing a duplicated track
  once deduplicates it, and the copy it re-adds gets a new added date.
- `plan check` refreshes each playlist from Spotify, looks up tracks not
  stored locally (at most 100 per check), reports every problem at once
  (`problems` in `--json`), and records the check. `plan apply` refuses a
  plan that was not checked, was already applied, or whose playlists changed
  since the check. If it stops part way (quota, an error, Ctrl-C), rerunning
  `plan apply` resumes: it works out from the playlists whether the last
  request went through. A create it did not hear back about is matched to
  a new, empty playlist of yours with that name and description; if none
  shows up it stops rather than risk a duplicate, and
  `plan apply --resend-create` sends it again. `plan log` lists stopped
  applies.
- `undo` writes a plan; check and apply it like any other. By default it
  restores the playlist (and its name and description) to before the latest
  plan apply that changed it, from the track list that apply recorded;
  `--plan <apply ID>` restores every playlist an apply changed, and lists
  later applies whose changes to them are undone too. Undoing an undo
  redoes. `plan_log` keeps every apply; a check is deleted once its plan is
  applied, or after 30 days. Re-added tracks get a new added date;
  local files cannot be re-added. Undoing a create deletes the playlist;
  undoing a delete restores it.
- `delete` removes a playlist from your library, as the Spotify app does
  (Spotify has no real delete). spindle makes it private first; `restore`
  (by ID), `undo`, or Recover playlists in your Spotify account settings
  (90 days) bring it back. It needs the user-library-modify scope: run
  `spindle auth login` again if `spindle auth status` reports it missing.
- Playlists with unavailable entries (Spotify returns no item for them)
  cannot be reordered or added to at a position; append or remove instead.

## Output and exit codes

Every command prints a compact table, or JSON with `--json`; flags go after
the command name (`spindle top artists --json`). Lists show 20
rows by default (`--limit 0` for all); in JSON they are
`{"items": [...], "total": N, "shown": N, "hint": "..."}`, where `hint`
says how to narrow the list when it was cut.

In a terminal, output is coloured and tables fit the window: long text is
cut short with an ellipsis, and the last column wraps. Piped or redirected
output (and what agents read) is plain text with long names cut at 48
columns. `NO_COLOR=1` turns colour off; `CLICOLOR_FORCE=1` keeps it on when
piping, for example into `less -R`.

Errors go to stderr with the command that fixes them:

```
error: no playlist in the local library matches "Sunday Slwo"
note: only your library, your own playlists, plays and top items are stored; run spindle sync if it is new
fix: spindle find 'Sunday Slwo'
```

With `--json` an error is
`{"error", "fix", "note", "candidates", "suggestions", "problems", "exit_code"}`:
`candidates` are the matches of an ambiguous name, `suggestions` the closest
vocabulary tags for each unknown tag, and `problems` every bad item of a
refused batch or plan (each with `where`, `error` and its own `fix`).

| Exit code | Meaning |
| --- | --- |
| 0 | success |
| 1 | any other error |
| 2 | usage: bad arguments or flags, an invalid plan or batch |
| 3 | not found, or a name matched more than one thing, or no database yet (`spindle sync`) |
| 4 | configuration or login needed, or the account is not allowed |
| 69 | not available on this platform (`schedule install` on Linux) |
| 75 | try again later: Spotify asked spindle to back off (the error says until when), Last.fm is rate limiting or down, another sync or apply is running, or `plan check` found Spotify still showing a playlist as it was before the last apply |

After a 429 from Spotify, spindle records the back-off until the time
Spotify gave. A rate limit pauses every command that would call Spotify
(except `auth status`). A `QUOTA_EXCEEDED` (counted per developer account,
over what behaves like a rolling 24 hours) pauses only what uses that quota
bucket: `playlists` (playlist sync, `plan check`, `plan apply`, `undo`),
`library` (saved items; also `plan apply` of a delete or restore), `plays`,
`top`, or `catalog` (artist lookups, `resolve`); other sync steps still run.
Paused commands exit 75; `spindle sync status` lists each back-off, and
`--force` overrides them.

spindle keeps requests down: playlists are re-read only when their snapshot
changed, plan check and apply read many playlists from the playlist list
(50 a request), and deletes and restores go to Spotify 40 at a time.

## Files

| What | Where |
| --- | --- |
| Config | `~/.config/spindle/config.json` |
| Spotify token | `~/.config/spindle/token.json` (mode 0600) |
| Database | `~/.local/share/spindle/spindle.db` |
| Daily backups (last 7) | `~/.local/share/spindle/backups/` |
| Scheduled sync log | `~/.local/share/spindle/sync.log` |
| launchd job | `~/Library/LaunchAgents/com.github.michaelyang12.spindle.sync.plist` |

`XDG_CONFIG_HOME` and `XDG_DATA_HOME` move these when set.

## Development

```sh
go build ./... && go vet ./... && go test ./...
```

Tests run against a fake Spotify server (`internal/fakespotify`) and a fake
Last.fm; none call the live APIs. Migrations are embedded and append-only.

Releases use GoReleaser (`.goreleaser.yaml`): macOS and Linux binaries for
amd64 and arm64, and a cask in the `michaelyang12/homebrew-tap` repository.
`goreleaser release --snapshot --clean` builds everything into `dist/`
without publishing. A real release needs the GitHub repository as the `origin`
remote, a `vX.Y.Z` tag, `GITHUB_TOKEN`, and `HOMEBREW_TAP_GITHUB_TOKEN` with
write access to the tap.
