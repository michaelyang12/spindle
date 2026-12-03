---
name: spindle
description: Use when the user asks about their own Spotify listening (taste, top artists or tracks, liked songs, listening habits) or their own Spotify playlists (build, reorganise, deduplicate, undo); wants music in their library tagged or noted; or wants new music like what they already love. Works through the local spindle CLI. Not for writing music-related software.
---

# spindle

Run `spindle help agents` and follow it: who to ask before what, ground
rules, and playbooks for setting up, describing their taste, building and
reorganising playlists, undoing, tagging tracks and discovering music.

Start with `spindle sync status` and `spindle profile`. Write flags after
the command (`spindle profile --json`). With `--json`, output follows a
versioned contract: `spindle contract --json` lists every command, its
effects, error codes and whether it needs the user's OK; schemas and
guarantees are in `docs/contract/` of the spindle repository.

Never without the user's OK: `spindle plan apply` (only after they have seen
the `spindle plan check` diff; pass its `--check-id`), `spindle playlist
manage`, `spindle vocab add`, `vocab rename` or `vocab rm`, anything with
`--force` or `--overwrite`, `spindle migrate`, and `spindle auth`, `spindle
config` or `spindle schedule` changes. On exit 4, 6 or 75, tell the user what
the error says rather than running its action; on 75 wait until
`error.retry.not_before`.

If `spindle` is not installed, tell the user:
`brew install --cask michaelyang12/tap/spindle`.
