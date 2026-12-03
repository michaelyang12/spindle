# Commands

The manifest (`spindle contract --json`) is the machine-readable form of
this page and the source of truth for it; a test checks that the two agree.
Every command takes `--json`. Output schemas are
`urn:spindle:<schema>:2` in `schemas/out/`; every error is
`urn:spindle:error:2`.

Legend. **Spotify**: buckets the command may spend (`-` = never calls
Spotify). **DB**: `r` reads (read-only open), `w` writes, `-` none; `+create`
and `+migrate` mark the only commands that create or migrate the database.
**Lock**: `sync` or `token` (see G6). **Ask**: needs the person's OK
before an agent runs it. **Idem.**: idempotency class (G3). Codes are the
command-specific error codes beyond the common ones every command can
return (`usage`, `internal`, `interrupted`, `no_database`,
`db_migration_required`, `db_schema_newer`, `busy`).

## Library reads

| Command | Schema | Spotify | DB | Idem. | Codes |
| --- | --- | --- | --- | --- | --- |
| `find <words>` | `find` | - | r | read_only | `kind_mismatch` |
| `show track\|artist\|album\|playlist <ref>` | `show.track`, `show.artist`, `show.album`, `show.playlist` | - | r | read_only | `not_found`, `ambiguous`, `kind_mismatch` |
| `profile` | `profile` | - | r | read_only | |
| `top artists\|tracks` | `top.artists`, `top.tracks` | - | r | read_only | `no_data_yet` |
| `top tags` | `top.tags` | - | r | read_only | `no_data_yet` |
| `tag ls [tags]` | `tag.ls` | - | r | read_only | `unknown_tag` |
| `playlist ls` | `playlist.ls` | - | r | read_only | |
| `audit` | `audit` | - | r | read_only | |
| `sql <query>` | `sql` | - | r | read_only | `invalid_query` |
| `schema [table]` | `schema` | - | r | read_only | `not_found` |
| `plan log` | `plan.log` | - | r | read_only | |
| `vocab ls` | `vocab.ls` | - | r | read_only | |
| `export` | `export`, or `export.write` with `--output` | - | r | read_only | `output_exists`, `invalid_input` |
| `sync status` | `sync.status` | - | r | read_only | |

## Lookups that may call Spotify

| Command | Schema | Spotify | DB | Idem. | Codes |
| --- | --- | --- | --- | --- | --- |
| `resolve <query>... \| -` | `resolve` | catalog, only for queries the library does not answer | w (records back-offs) | repeatable | `backed_off`, `rate_limited`, `quota_exceeded`, `auth_required`, `config_missing`, `run_cap`, `spotify_unavailable`, `invalid_input`, `kind_mismatch` |

## Judgment writes (local)

| Command | Schema | Spotify | DB | Ask | Idem. | Codes |
| --- | --- | --- | --- | --- | --- | --- |
| `tag add <subjects...> <tags...> --reason` | `tag.write` | - | w | | repeatable | `not_found`, `ambiguous`, `unknown_tag`, input problems |
| `tag rm <subjects...> <tags...> --reason` | `tag.write` | - | w | | repeatable | as `tag add` |
| `tag apply <file\|->` | `tag.write` | - | w | | repeatable | as `tag add`, `duplicate_subject`, `invalid_input` |
| `note <subjects...> <text>` | `note.write` | - | w | | repeatable | `not_found`, `ambiguous` |
| `vocab add` | `vocab.change` | - | w | yes | repeatable | `conflict` |
| `vocab alias`, `vocab unalias` | `vocab.change` | - | w | | repeatable | `unknown_tag`, `conflict` |
| `vocab rename`, `vocab rm` | `vocab.change` | - | w | yes | repeatable | `unknown_tag`, `conflict` |
| `playlist manage`, `playlist unmanage` | `playlist.manage` | - | w | manage: yes | repeatable | `not_found`, `ambiguous` |

## Playlist changes

| Command | Schema | Spotify | DB | Lock | Ask | Idem. | Codes |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `plan check <file\|->` | `plan.check` | playlists; catalog for tracks not stored locally | w | | | append | input problems, `not_found`, `ambiguous`, `not_managed`, `stale_read`, `backed_off`, `rate_limited`, `quota_exceeded`, `auth_required`, `forbidden`, `spotify_unavailable` |
| `plan apply <file\|-> [--check-id N]` | `plan.apply` | playlists; library for delete and restore | w | sync | yes | replay, resumable | `not_checked`, `check_superseded`, `check_expired`, `check_mismatch`, `playlist_changed_since_check`, `resume_conflict`, `not_managed`, `playlist_not_in_library`, `create_name_taken`, `create_pending`, `locked`, back-off and Spotify codes |
| `undo <playlist> -o <file>`, `undo --apply N -o <file>` | `undo` | playlists | w | | | repeatable | `nothing_to_undo`, `no_apply_changed_playlist`, `output_exists`, `not_found`, `ambiguous`, back-off and Spotify codes |

`undo` writes a plan file; it changes nothing in Spotify.

## Sync, setup and the environment

| Command | Schema | Spotify | DB | Lock | Ask | Idem. | Codes |
| --- | --- | --- | --- | --- | --- | --- | --- |
| `sync` | `sync` | plays, library, playlists, top, catalog, account (per step) | w +create +migrate | sync | | resumable | `locked`, back-off and Spotify codes, `auth_required`, `config_missing`, `config_invalid` |
| `migrate` | `migrate` | - | w +migrate | sync | yes | repeatable | |
| `auth login` | `auth.status` | account | - | token | yes (only the person can run it) | repeatable | `config_missing`, `forbidden` |
| `auth status` | `auth.status` | account | w (records back-offs) | token | | read_only | `backed_off`, `rate_limited`, `quota_exceeded` fail the command; every other account-check failure (`auth_required`, `forbidden`, `spotify_unavailable`, `config_missing`) is reported in `data.account.error` with exit 0 |
| `auth logout` | `auth.logout` | - | - | token | yes | repeatable | |
| `config` | `config` | - | - | | | read_only | `config_invalid` |
| `config set <key> <value>`, `config unset <key>` | `config.change` | - | - | | yes | repeatable | `invalid_input` |
| `schedule status` | `schedule` | - | - | | | read_only | |
| `schedule install`, `schedule uninstall` | `schedule` | - | - | | yes | repeatable | `unsupported_platform` (Linux: an `external` crontab action) |

## Discovery

| Command | Schema | Notes |
| --- | --- | --- |
| `contract` | `contract` | the manifest: `contract`, `invocation`, `commands`, `schemas`, `error_codes`, `exit_codes`, `quota_model`, `sync_policy`, `retry_defaults`, `match_key_version`, `input_formats`, `env` |
| `contract schema <name or urn>` | `contract.schema` | one schema; without `--json` prints the bare schema |
| `version` | `version` | binary version, commit, contract, supported and current database schema, input formats, match-key version; `--version` with `--json` prints the same document |
| `help [topic]`, `<command> --help` | `help` | `{topic, media_type, text}`; an unknown topic is `unknown_help_topic` (exit 2) |
| `completion <shell>` | none | exempt: prints a shell script |

A command group run without a subcommand (`spindle plan`) is a `usage`
error (exit 2) listing the subcommands in `details.subcommands`; text mode
prints the group's help to stderr.

## Flags shared across commands

| Flag | Commands | Meaning |
| --- | --- | --- |
| `--json` | all | the documents in [README.md](README.md#documents) |
| `--limit N`, `--offset N` | every command whose output has a List | see [Lists](README.md#list); default limit 20, except `vocab ls` (0, no cap) and match candidates (see [matching.md](matching.md#per-command)) |
| `--as-of <timestamp>` | every command with `db: r` or `w`, `sync status` | the evaluation time (G2) |
| `--force` | Spotify-calling commands | skip recorded back-offs; always needs the person's OK |
| `--overwrite` | `undo`, `export --output` | replace an existing file; needs the person's OK |
| `--skip-if-locked` | `sync` | exit 0 with outcome `none` when another run holds the lock |
| `--check-id N` | `plan apply` | apply exactly that check |
| `--resend-create` | `plan apply` | recreate a playlist the person confirmed was never created; needs their OK |
| `--quiet` | `sync` | no human-readable output; never changes the exit code or a document |
