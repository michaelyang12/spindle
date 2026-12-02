# spindle

spindle copies your Spotify library into a local SQLite database, adds Last.fm
data, records judgments about your music, and edits opted-in playlists through
reviewed plan files. It is built to be driven by an agent such as Claude: every
command prints a compact table by default and JSON with `--json`.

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
   so play history depends on syncing regularly.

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

Tags come from a fixed vocabulary of moods, energy levels (ranked
low < mid < high < peak), contexts and genres; aliases such as `chill` map to
`calm`. Every tag added or removed, and every note, is kept as an append-only
judgment with its reason.

```sh
spindle vocab ls                            # the vocabulary, aliases and usage
spindle tag add track:"Khruangbin - Maria También" warm mid dinner --reason "unhurried groove"
spindle tag rm spotify:track:6Ga9n1uOhK1T1F1oTeNFMw dinner --reason "too sparse"
spindle tag ls focus low --type track       # what currently carries all these tags
spindle note artist:Khruangbin "best as a late-night backdrop"
spindle vocab add bittersweet --kind mood   # or: spindle vocab alias mellow calm
spindle export > judgments.yaml             # vocabulary and full history
```

Subjects are Spotify URIs or URLs, or `type:ref` (track, artist, album,
playlist; ref is an ID or a name). `-` reads subjects from stdin, one per line.
Unknown tags are refused with suggestions and the `vocab add` command. A
subject has one energy level, so adding one replaces the previous one.

The seed vocabulary is a starting proposal:

| Kind | Tags |
| --- | --- |
| energy | low, mid, high, peak |
| mood | calm, warm, melancholy, euphoric, dark, dreamy, playful, tense, romantic, nostalgic |
| context | focus, workout, commute, party, dinner, morning, late night, sleep, road trip |
| genre | soul, funk, jazz, hip hop, r&b, electronic, ambient, house, rock, indie, folk, pop, classical, latin, psychedelic |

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
