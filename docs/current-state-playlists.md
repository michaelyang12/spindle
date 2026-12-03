# spindle: current-state playlists, plan-log undo, delete

*Status: Draft · 2026-12-02*

## Overview
spindle stores a full copy of a playlist every time sync sees it change, and links those copies to applies so undo can restore any of them. That is not how spindle is used: changes are reviewed with plan check before apply, and the realistic need is "undo what I just applied", not "restore last week". The version tables grow with every app edit, and their apply links are already unreliable (post-apply versions recorded as source=sync, plan_id shifted by one apply, the result of apply #6 never stored). Redesign: the database holds current state; plan_log is the only record of what spindle changed and the only source for undo. Then add a delete op, then run the library cleanup.

## Goals / Non-Goals
- **Goal:** playlist_items holds current contents only; storage does not grow with app edits.
- **Goal:** undo any apply from plan_log alone; default is the latest apply that changed the playlist.
- **Goal:** a delete op for managed playlists, undoable like any other op.
- **Non-goal:** restoring states made in the Spotify app; reverting one old apply while keeping later changes; a separate history database.
- **Unchanged:** plays, catalog (tracks, albums, artists), top captures, judgments, Last.fm data.

## Architecture
Storage
- playlist_items keyed by (playlist_id, position), no snapshot dimension. Sync replaces a playlist's rows when Spotify's snapshot_id differs from playlists.snapshot_id.
- playlists.snapshot_id stays: sync skips unchanged playlists; plan check's stale-read guard (replaced()) uses version IDs from plan_log, not stored items.
- playlist_snapshots, TagSnapshot, `undo --to` and `playlist history` are removed.
- plan_log: State.Before gains `items` (ordered track URIs, unavailable entries aside), recorded by plan check and copied into the apply. Applies are kept; a check is deleted once its plan is applied, or after 30 days unapplied (store.PruneChecks, run on every check and apply).

Undo
- `undo <playlist>`: latest ok apply that changed it -> before -> ops (set items, rename, re-add if deleted). Written as an ordinary plan; check, then apply.
- `undo --plan <id>`: any apply; lists later applies that changed the same playlists (`later_applies`; their changes are lost too, and the diff shows it). Whether that warns or refuses is laterPolicy in internal/plan/undo.go.
- Undo is itself an apply, so undoing an undo redoes.

Delete and restore ops: `{"op": "delete", "playlist": "<ID or exact name>"}` or `{"op": "delete", "playlists": [...]}`, `{"op": "restore", "playlist": "<ID>", "public": true}`
- Managed playlists only. Ops after a delete on the same playlist are refused unless a restore comes first; a plan cannot delete a playlist it creates. A deleted playlist resolves by ID only (names resolve over library playlists).
- Apply (safe to repeat): consecutive deletes = one DELETE /me/library?uris=spotify:playlist:<id>,... per 40 playlists, visibility left alone (spindle no longer makes a playlist private first); restore = PUT /me/library the same way, then public true if asked. Unfollow (DELETE /playlists/{id}/followers) was removed in Spotify's February 2026 changes. Needs the user-library-modify scope (added to spindle's scopes; one more `spindle auth login`).
- After: playlists.removed_at set; the row and items stay so tags, notes and undo still work. Sync keeps it removed (not listed); a by-ID refresh no longer clears removed_at, only a library listing, a create or a restore does.
- before records public and removed. Undo of a delete: restore (visibility untouched), then set/rename if needed. Undo of a create or a restore: delete. Spotify's Recover playlists page (90 days) is the backstop.
- fakespotify: /me/library PUT and DELETE for playlists; unfollowed playlists leave GET /me/playlists but still read by ID.

Migration 0009
- Copy each playlist's current snapshot items into the new playlist_items; drop older items and playlist_snapshots.
- Backfill before.items on existing apply rows from their stored before-snapshot where present, so applies 2-10 stay undoable.
- Delete check rows whose plan was applied; set compact.pending so the store VACUUMs.
- Irreversible; the nightly `sync --backup` copy is the rollback.

## Milestones
- [x] M1: current-state storage, plan-log undo, migration 0009 (syncer, store, plan, undo, CLI, schema docs, AGENTS.md, SKILL.md, README, tests)
- [x] M2: delete and restore ops (Spotify client, fakespotify, check/apply/undo, docs, tests)
- [x] M2b: quota: per-bucket back-off; library and playlists sync every 12 h (plays hourly); check/apply read playlist metadata from the list (50 a request); library writes batched 40 a request; no read-back for deleted playlists. 45 deletes: ~8 requests each before, 49 total now.
- [ ] M2 live test on `Untitled Playlist` (3HAtuWlj8Y4jhQh4kyJNf8): auth login for the new scope, delete, look for it on Recover playlists, undo
- [ ] M3: cleanup, after Spotify's back-off clears. Plan A: create `retire me` (136 tracks), `gym` (54), `dance` (95); delete finding-1 playlists (13), dropped memory playlists (8), gym sources (7), dance sources (6). Plan B: delete the 41 playlists of 5 tracks or fewer. 75 deletes total; scope in ~/.local/share/spindle/plans/cleanup-scope-2026-12-02.json.

## Open Questions
- Does PUT /me/library restore an owned deleted playlist with its tracks? Do API-removed playlists show on Recover playlists? Does GET /playlists/{id} still read one (check and undo rely on it)?
- Quota (measured 2026-12-02): per developer account, rolling 24 h, per bucket; the playlist bucket ran out after ~800 requests.
- Keep the playlist_current view name as an alias for existing `spindle sql` queries, or drop it?
- 30-day retention for unapplied check rows: right number?
- laterPolicy: undo --plan over later applies warns (current) or refuses?
