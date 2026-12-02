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

4. Sync:

   ```sh
   spindle sync
   ```

5. Keep it current (macOS): an hourly launchd job runs
   `spindle sync --quiet --backup`. Spotify only exposes your last 50 plays,
   so play history depends on syncing regularly.

   ```sh
   spindle schedule install
   spindle sync status
   ```

   On Linux, run the same command from cron or a systemd timer.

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
