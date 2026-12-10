---
name: spindle
description: Use when the user asks about their own Spotify listening (taste, top artists or tracks, liked songs, listening habits) or their own Spotify playlists (build, reorganise, deduplicate, undo); wants music in their library tagged or noted; or wants new music like what they already love. Works through the local spindle CLI. Not for writing music-related software.
---

# spindle

Run `spindle help agents` and follow it: who to ask before what, ground
rules, and playbooks for setting up, describing their taste, building and
reorganising playlists, scheduled jobs, undoing, tagging tracks and
discovering music.

Start with `spindle account ls`, `spindle sync status` and
`spindle profile`. Write flags after the command (`spindle profile --json`).
When more than one account exists (one per Spotify user), ask whose library
you are working on and pass `--account <name>` on every command. Each
account keeps its plans and jobs under
`~/.local/share/spindle/accounts/<name>/plans/` and `.../jobs/`.

Never without the user's OK: `spindle plan apply` (only after they have seen
the `spindle plan check` diff), `spindle playlist manage`, `spindle vocab add`,
`vocab rename` or `vocab rm`, `spindle job enable`, `job run` or `job rm`,
`spindle tick`, anything with `--force`, and `spindle auth`, `spindle config`,
`spindle schedule` or `spindle account use` and `account rename` changes. On exit 4 or 75, tell the
user what the error says rather than running its fix.

If `spindle` is not installed, tell the user:
`brew install --cask michaelyang12/tap/spindle`.
