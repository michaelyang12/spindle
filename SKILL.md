---
name: spindle
description: Use when the user asks about their music taste, Spotify library, listening habits or playlists; wants a playlist built, reorganised, deduplicated or undone; wants tracks or artists tagged or noted; or wants new music like what they already love. Works through the local spindle CLI.
---

# spindle

Run `spindle help agents` and follow it: ground rules, then playbooks for
building a playlist, reorganising playlists, tagging tracks and discovering
music. It is the same text as AGENTS.md in the spindle repository.

Start with `spindle sync status` and `spindle profile`. Change playlists only
through `spindle plan check` and, once the user has seen the diff and agreed,
`spindle plan apply`.
