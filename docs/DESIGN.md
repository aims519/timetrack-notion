# timetrack-notion — Design Notes

A small Go CLI for tracking time against tasks. It works fully offline, stores tracked times along with a read-only cache of associated Notion tasks/projects in a local SQLite database, and syncs completed entries to Notion.

Status: design draft, v1 scope. Binary name `tt` is a placeholder. Deferred features are in [DESIGN-LATER.md](DESIGN-LATER.md); open questions and past decisions are in §11.

## Contents

- [1. Scope](#1-scope)
- [2. Concepts](#2-concepts)
- [3. Commands](#3-commands)
  - [3.1 Timer](#31-timer)
  - [3.2 Entries](#32-entries)
  - [3.3 Sync](#33-sync)
  - [3.4 Setup and tasks](#34-setup-and-tasks)
- [4. Data model](#4-data-model)
- [5. Notion setup and `init`](#5-notion-setup-and-init)
- [6. Sync](#6-sync)
  - [6.1 What is pushed](#61-what-is-pushed)
  - [6.2 Idempotency](#62-idempotency)
  - [6.3 Failure handling](#63-failure-handling)
  - [6.4 Output and exit codes](#64-output-and-exit-codes)
  - [6.5 Sync lock and scheduled sync](#65-sync-lock-and-scheduled-sync)
- [7. Command errors vs sync failures](#7-command-errors-vs-sync-failures)
- [8. Agent-friendly interface](#8-agent-friendly-interface)
- [9. Secrets](#9-secrets)
- [10. Implementation notes](#10-implementation-notes)
- [11. Decision log and open questions](#11-decision-log-and-open-questions)

## 1. Scope

**In v1:**

- Start/stop a single timer, with or without a task; log time after the fact (`add`, backdated `start`/`stop`).
- Attach tasks to entries later; edit and delete entries.
- Choose a task by page ID, short ID or order number, or from an interactive picker.
- Inspect the running timer (`status`) and past entries (`list`).
- Time from the first run; `init` connects to Notion later without losing anything (§4).
- Push stopped, task-attached entries to Notion (`sync`) idempotently, with retries, one sync at a time.

**Not in v1:** pulling Notion edits back down (entries are push-only; tasks are a read-only cache); multiple users, reports, invoicing, a TUI or web UI, a daemon; syncing a running timer.

**Deferred** ([DESIGN-LATER.md](DESIGN-LATER.md)): automatic sync after changes; multiple contexts and the OS keychain; `tt config`; `HH:MM` meaning yesterday and full DST handling; task name matching; `sync --dry-run` and the schema check; `sync --strict`; the rollup offer in `init`; an option to indent JSON output; choosing between data sources in `init`.

**Stretch:** `tt import <toggl.csv>` (backfill Toggl history as unattached entries); `sync --push-unattached`; an opt-in semantic task matcher.

## 2. Concepts

| Term | Meaning |
|---|---|
| **Entry** | A time span: `start`, `end` (null while running), optional `description`, optional `task`. Identified by a locally generated UUID. |
| **Task** | A page in the Notion tasks database, identified by its page ID. Names and order numbers are display hints and not unique. |
| **Project** | A page in the Notion projects database. Tasks relate to it; it scopes task selection. |
| **Context** | The Notion configuration (databases, property mapping, default project), stored with the entries. v1 has exactly one. It is **local-only** until `init` **connects** it. |
| **Sync state** | Per entry: `pending` (everything a sync needs is present, but it hasn't been synced yet), `synced`, `failed` (temporary Notion error, retried next run, counted as pending by `status`) or `blocked` (a sync was attempted and failed permanently; needs fixing). An entry that needs more before a sync can be attempted, because it is running or has no task, is **waiting**; this is derived, not stored, so such an entry is stored as `pending` but counted as waiting. A tombstoned entry is pending until its row is trashed. |

Only **one timer runs at a time**.

## 3. Commands

Global flags: `--output table|json` (default `table`), `--no-input` (never prompt), `--yes` (confirm destructive actions). Exit codes: §8.

### 3.1 Timer

| Command | Behaviour |
|---|---|
| `tt start [description] [-t, --task SELECTOR \| --pick] [--all] [--switch] [--at TIME \| --ago DURATION]` | Needs a description, a task, or both. `--all` adds done tasks to order numbers and the picker. Fails with `timer_running` if a timer is running, unless `--switch`, which stops it and starts the new one at the same instant in one transaction (with `--at`/`--ago`, that instant must be after the old entry's start). The start time is captured before any lookup or picker, so time spent choosing isn't lost; the task is resolved before the transaction, so a failed lookup or cancelled picker leaves the old timer running. |
| `tt stop [--at TIME \| --ago DURATION]` | Stops the running timer. Prints the closed entry. |
| `tt status` | Running entry, elapsed time, today's total, and pending / blocked / waiting counts. Warns if the timer has run over 12 hours, and says so if the context isn't connected. Always exits 0. |

**Time arguments.** `--at`, `--start`, `--end` take `HH:MM` or RFC 3339; `--ago`, `--duration` take durations (`10m`, `1h30m`). No time may be in the future and an end must follow its start, else `invalid_time` (exit 2). Overlapping entries are allowed, with an `overlap` warning.

`HH:MM` always means **today** in the local zone: a time not yet reached is `invalid_time`, so anything earlier (a timer left overnight, an entry across midnight) needs RFC 3339. On DST change days a non-existent or repeated `HH:MM` is also `invalid_time`, with a hint to pass an offset.

**Time zone.** Stored in UTC; JSON is always UTC. Input, table output and the `list` day/week boundaries use the system zone, or `TT_TIMEZONE` (an IANA name; unknown names are `usage`, exit 2). Set but empty, `TT_TIMEZONE` is also `usage`: only an unset `TT_TIMEZONE` falls back to the system zone. `--week` is the ISO week, Monday to Sunday.

**Task selector** (`--task` on `start`, `add`, `edit` and `list`; the argument of `attach`). The first rule that matches anything decides:

1. **Full page ID**, with or without dashes.
2. **Short ID**: a suffix of the page ID, at least 6 characters (pages created together share prefixes, not suffixes). Displayed as the shortest unique suffix in the cache.
3. **Order number** such as `4.1`, among the current project's open tasks.

IDs match the whole cache, done tasks included. Order numbers and the picker cover only the current project's open tasks; `--all` adds done tasks, and `list` always includes them. Anything else is `not_found` (exit 3); there is no name matching in v1. Several matches prompt (interactive) or fail with `ambiguous_selector` (exit 3) listing candidates; `list` never prompts, so it always fails (decision 30). Tasks marked gone (§4) never match.

`--pick` opens a picker over the current project's open tasks, sorted by Order, then name, unordered last. It is mutually exclusive with `--task` and a usage error without a terminal; `--task` always needs a value. **Cancelling the picker changes nothing** and exits 2 (`cancelled`).

The resolved task is always echoed (name and short ID), so a wrong match is seen at once. Scripts and agents should use full page IDs from `tt task list --output json`.

**Task refresh.** Resolving a selector refreshes the task cache if it is older than 10 minutes: incremental, blocking, capped at 2s. On timeout or error it uses the cache, says so, and skips blocking refreshes for a minute, so working offline stays fast.

In a local-only context there is no task cache: selectors and `--pick` fail with `not_initialised` (exit 5).

### 3.2 Entries

| Command | Behaviour |
|---|---|
| `tt list [--week \| --since/--until DATE] [--task S] [--project NAME] [--unattached] [--unsynced] [--limit N] [--wide]` | Today's entries by default, chronological. An entry belongs to the day it started. `--since` and `--until` take a date (`YYYY-MM-DD`) in the local zone, and both days are included. `--unattached` and `--unsynced` are filters: each lists only those entries, where plain `list` includes them with the rest. `--task` takes a selector (§3.1), done tasks included; there is no `--pick`. `--project` takes a name, matched as in `task list --project`; the default project doesn't apply. `--wide` stops truncation. |
| `tt attach [selector] [--entry ID] [--all]` | Links a task to the running entry, else the most recent one, or `--entry`. With no selector it opens the picker (so a selector is required without a terminal). `--all` adds done tasks to order numbers and the picker (§5). Needs a connected context. |
| `tt edit <entry> [--description] [--start] [--end] [--task S \| --pick] [--all]` | Needs at least one of the flags other than `--all`, else `usage`. `--all` adds done tasks to order numbers and the picker (§5). Any change makes the entry `pending`, including a `blocked` one; a synced entry's Notion row is updated next sync. `--end` can't be set on a running entry (use `stop --at`). No detaching a task in v1. `--description ""` clears the description, stored as null, not an empty string. Like `start` and `add`, the edited entry needs a description, a task, or both, so clearing the description of an entry with no task (and no `--task` or `--pick` in the same edit) is `usage`. If another command changes the entry after `edit` reads it, nothing is written and it fails with `entry_changed` (decision 31). |
| `tt delete <entry> [--yes] [--dry-run]` | Removed outright only if no Notion create was ever attempted (`create_attempted_at` null); otherwise tombstoned, and the next sync trashes the row. `--dry-run` says which, changing nothing. Deleting the running entry frees the timer. |
| `tt add [description] [-t S \| --pick] <span>` | Logs a finished entry without touching the timer. Span: `--start`+`--end`, `--start`+`--duration`, `--end`+`--duration`, or `--duration` or `--start` alone (ending now). Needs a description, a task, or both. |

Entries display their description, else the task name. Descriptions are at most 2000 characters (a Notion limit), else `usage`. An entry is selected by a unique UUID prefix of at least 7 characters, matched ignoring case. Deleted entries never match. A prefix that matches nothing is `not_found`; one that matches several fails with `ambiguous_selector` (exit 3), listing them (§8). An explicit entry never falls back to another: `attach --entry` uses the running or most recent entry only when `--entry` isn't given.

### 3.3 Sync

`tt sync [--retry-blocked]`: see §6. Needs a connected context. Nothing syncs automatically in v1; run it by hand or on a schedule (§6.5).

### 3.4 Setup and tasks

| Command | Behaviour |
|---|---|
| `tt init [--tasks-db ID] [--projects-db ID] [--parent-page ID] [--project NAME]` | Connects the context to Notion (§5). `--tasks-db` and `--projects-db` take database IDs, as shown in each database's URL; `init` looks up their data sources. Every prompt has a flag. Safe to re-run; also how the default project is changed. |
| `tt task list [--project NAME] [--all] [--limit N]` | Cached tasks with order, short ID and name; open tasks in the current project by default, `--all` adds done tasks. Refreshes the cache first if stale, as in §3.1; a failed refresh, or one skipped by the back-off, warns (`task_cache_stale`) and lists from the cache. With no `NOTION_TOKEN` it lists from the cache without refreshing or warning. How scripts discover task IDs. |
| `tt task refresh [--full]` | Refreshes now, ignoring TTL and back-off. `--full` also detects deleted or trashed tasks. |

## 4. Data model

One **SQLite database** (pure-Go driver) in the data directory, overridden by `TT_DB`. There is no config file: the context lives in the same database as the entries, so they can't drift apart and one backup covers both. Tokens are never stored (§9).

**Location.** By default the database is `tt.db` in `$XDG_DATA_HOME/tt` on any OS. If `XDG_DATA_HOME` is unset, empty or not an absolute path, it's in `%LOCALAPPDATA%\tt` on Windows and `~/.local/share/tt` everywhere else, including macOS (not `~/Library/Application Support`). `TT_DB` is the path to the database file itself and is used whenever it's set; set but empty, it fails with `database_unusable`, and only an unset `TT_DB` falls back to the default. The **data directory** is whichever directory holds the database, so with `TT_DB` set it's that file's parent; the sync lock (§6.5) lives there too. `tt` creates the default data directory (mode `0700`) if it's missing, but never the parent of a `TT_DB` path: if that doesn't exist, the command fails with `database_unusable`.

Tables: `contexts`, `entries`, `tasks`, `projects`, `cache_state`, `schema_migrations`. Context-owned tables carry `context_id` (a foreign key to `contexts.id`), so adding contexts later needs no migration of them. Foreign keys are on; WAL mode with a busy timeout lets a command run while a sync does. **Every command commits locally before any network call, and no transaction spans one.** If the database is lost, `init` rebuilds the context from Notion; only unsynced entries are lost.

Each table is listed as **Column | Notes**. A `*` after a column name marks it **nullable**; every other column is `NOT NULL`. PK is primary key, FK is foreign key. Timestamps are UTC.

### `contexts`

Exactly one row in v1.

| Column | Notes |
|---|---|
| `id` | PK. UUID, never changed. |
| `tasks_data_source_id`* | Notion data-source ID of the tasks database. Null until `init`. |
| `projects_data_source_id`* | Notion data-source ID of the projects database. Null until `init`. |
| `entries_data_source_id`* | Notion data-source ID of the Time entries database. Null means **local-only**; there's no separate flag. |
| `property_map`* | JSON: the names of the project, order and done properties. Null until `init`. Order is left out if the tasks database doesn't have one (§5). Task and project names aren't mapped: each comes from its page's title property, found by type. |
| `default_project_page_id`* | Null if no default project. |
| `created_at` | |

The first migration inserts the single row, local-only. Goose reads the schema version once and doesn't re-check it inside each migration's transaction, so two concurrent first runs would both apply the first migration. Opening the database therefore holds a lock file beside it across the first open and the migrations, so concurrent first runs create one row ([#9](https://github.com/aims519/timetrack-notion/issues/9)).

While local-only, `start`, `stop`, `add`, `edit`, `delete`, `list` and `status` work with descriptions; `--task`, `--pick`, `list --project`, `attach`, `task` and `sync` fail with `not_initialised` (exit 5). `init` keeps the context's ID, so earlier entries simply remain, waiting to be attached.

### `entries`

| Column | Notes |
|---|---|
| `id` | PK. UUID; sent to Notion as `Local ID`, the idempotency key. |
| `context_id` | FK to `contexts.id`. |
| `start_utc` | Full precision; truncated to the minute only when sent (§5). |
| `end_utc`* | Null while running. Full precision, as for `start_utc`. |
| `description`* | At most 2000 characters. |
| `task_page_id`* | The task this time is for; null while unattached. Deliberately not an FK: a task can vanish from Notion and its entries must survive (they become `blocked`). |
| `entry_page_id`* | The entry's own Notion row; null until first pushed. |
| `create_attempted_at`* | Committed just before the first create request. Set with no `entry_page_id` means a row may exist unrecorded: sync looks it up by `Local ID` (§6.2), and `delete` tombstones. |
| `sync_state` | `pending`, `synced`, `failed` or `blocked` (§2). Every change sets `pending`. |
| `sync_error`* | The last sync error. |
| `sync_error_code`* | The last sync error's code (`task_not_found`, `row_missing`, …), so `--retry-blocked` can tell how to retry (§6.3). Not constrained to a list: the sync engine's codes are the only values, and new ones would otherwise need a table rebuild. Null for errors saved before the column was added. |
| `updated_at` | Bumped by every change. Sync marks an entry `synced` only if this hasn't changed since it read the entry (§6.3). |
| `synced_at`* | When the last push succeeded. |
| `deleted_at`* | Tombstone. |

One running timer is enforced by a partial unique index on a constant (indexing a nullable column wouldn't work, as SQLite treats NULLs as distinct):

```sql
CREATE UNIQUE INDEX one_running ON entries ((1))
  WHERE end_utc IS NULL AND deleted_at IS NULL;
```

### `tasks`

A read-only cache of the tasks database.

| Column | Notes |
|---|---|
| `context_id` | PK with `page_id`. FK to `contexts.id`. |
| `page_id` | PK with `context_id`. Notion page ID, stored without dashes. |
| `name` | |
| `project_page_id`* | Null if the task has no project. |
| `sort_order`* | The Order property as a real number (such as `4.1`). Not unique. |
| `done` | Boolean. |
| `last_edited_time` | From Notion; drives incremental refresh. |
| `gone_at`* | Set when a full refresh no longer finds the task; cleared if it reappears. |

Tasks with `gone_at` set keep their names for display but are excluded from matching, the picker and `task list`. Short IDs are derived from the cached page IDs, not stored.

### `projects`

A read-only cache of the projects database.

| Column | Notes |
|---|---|
| `context_id` | PK with `page_id`. FK to `contexts.id`. |
| `page_id` | PK with `context_id`. |
| `name` | |
| `gone_at`* | As for `tasks`. |

### `cache_state`

One row per context. Its timestamps are null until the first refresh of each kind.

| Column | Notes |
|---|---|
| `context_id` | PK. FK to `contexts.id`. |
| `tasks_refreshed_at`* | Last successful refresh. Incremental refreshes ask for edits since then, minus a small overlap for clock skew. |
| `tasks_refresh_failed_at`* | Last failed or timed-out refresh; drives the one-minute back-off (§3.1). |
| `tasks_full_refreshed_at`* | Last full refresh. |
| `projects_refreshed_at`* | Last projects refresh. |

### `schema_migrations`

Created and written by [goose](https://github.com/pressly/goose), which runs the migrations; `tt` only reads it. The layout is goose's, not ours:

| Column | Notes |
|---|---|
| `id` | PK, `AUTOINCREMENT`. |
| `version_id` | The migration's version. Goose also inserts a version `0` row when it creates the table. |
| `is_applied` | `1` for an applied migration. Always `1` here, since migrations never go down. |
| `tstamp` | When it was applied, as SQLite's `datetime('now')` (UTC, not RFC 3339). |

The database's schema version is the highest applied `version_id`. Migrations are SQL files embedded in the binary, numbered sequentially from 1 with no gaps (`0001_initial_schema.sql`, `0002_entries.sql`, …); a test enforces the numbering.

Migrations are forward-only, run at startup, one transaction each. A database from a newer binary is never touched (`database_too_new`, exit 5); an unreadable one is `database_unusable` (exit 5).

## 5. Notion setup and `init`

Needs a Notion internal integration shared on a parent page above the projects and tasks databases (an integration sees only pages shared with it, and a relation doesn't grant access).

```text
Parent page (shared with the integration)
├── Projects       (existing database)
├── Tasks          (existing database)
└── Time entries   (created by init)
```

`init` checks before creating anything, so re-running reuses what exists:

1. Validate `NOTION_TOKEN` with a "who am I" call; if unset, `no_token`.
2. Find the tasks and projects databases, by the IDs given in `--tasks-db` and `--projects-db` or at the prompts, and look up each one's data source (`GET /v1/databases/{id}` lists its `data_sources`). If none are visible, say which page to share. A database with more than one data source fails with `ambiguous_selector` (exit 3), listing them, with no prompt: `init` never chooses one (decision 23).
3. Settle the data-source IDs: each is the one just looked up if its database was given, otherwise the one stored in the context; if either is missing, `not_initialised`. Then map the task properties by detecting them, with no prompt or flag (decision 24). The project is the relation that targets the projects data source; if several do, the one named `Project`, ignoring case, and if none of them is, `ambiguous_selector` (exit 3), listing them. Done is a checkbox named `Done` and order is a number named `Order`, both matched ignoring case. A missing project or done fails with `not_found` (exit 3), before anything is created in Notion or saved to the context. A missing order only warns (`order_property_missing`): tasks then have no order numbers to select by, and sort by name.
4. Do a full task refresh with those IDs, which also fetches every project. This never uses the automatic refresh (§3.1), which can skip a recent refresh or match names from a previous database.
5. Choose a default project, matching `--project` or the prompt's answer against the refreshed cache by the same rules as `task list --project`. A wrong name fails here, before anything is created in Notion or saved to the context, so re-running with the right name is enough. With no name given, the stored default stays, unless the projects data source has changed: its projects are gone from the cache, so the default is cleared.
6. Create the **Time entries** database under the parent page, unless one is already stored, which is reused. When `--parent-page` is needed, and what stops `init` from reusing a stored database, are in decision 25; both are checked before the refresh in step 4. It has these properties:

   | Property | Type |
   |---|---|
   | Title | title (description, else task name, else "(no description)") |
   | Task | relation to the tasks database (two-way) |
   | Start, End | date with time |
   | Description | text |
   | Local ID | text |
   | Minutes | formula: whole minutes from Start to End |

7. Store the data-source IDs (the Time entries one comes from the create response), the property map and the default project in one transaction. Report how many earlier entries are waiting and suggest `tt attach --entry`.
8. Print the steps for adding a `Tracked (min)` rollup to the tasks database by hand, on every run, in both table and JSON output (§8). Nothing depends on it. The steps describe the relation to pick rather than naming it (decision 26).

Notion computes all totals; the tool never writes a duration, and never touches existing hand-maintained fields.

**Minutes.** Notion drops seconds from dates (verified in the spike), so the CLI truncates `start` and `end` to the minute itself before sending, and an entry's `minutes` is the difference of the truncated values. That makes the CLI and Notion's formula agree exactly. The trade-off is that an entry's `minutes` can be up to a minute more or less than its real length (`seconds`): 09:01:50 to 09:02:10 is 20 seconds but counts as 1 minute, and 09:01:00 to 09:01:59 is 59 seconds but counts as 0. The overs and unders cancel out across many entries, so totals don't drift. (Rounding each entry's length down instead would lose about 30 seconds per entry, every time.) An entry that counts as 0 minutes is still kept. Totals in `status` and `list` sum per-entry minutes, so they match the Notion rollup.

## 6. Sync

### 6.1 What is pushed

Stopped entries with a task attached, even if that task is marked done in Notion. Running and unattached entries are held back (`waiting`). Tombstoned entries trash their row (`in_trash: true`); one with no stored page ID is looked up by `Local ID` first and simply dropped if no row exists. Trashing an already-trashed row counts as success, but Notion rejects it with a 400 (`validation_error`), so on a 400 the page is retrieved: trashed is success, otherwise `bad_request` (§6.3, question 19).

`Start` and `End` are sent as UTC instants truncated to the minute, **never with `time_zone`**: Notion keeps the wall-clock digits and swaps in the named zone's offset, which changes the instant.

### 6.2 Idempotency

Before creating a row for an entry with no `entry_page_id`, query by `Local ID`, on every attempt, not just the first (a timed-out create may have succeeded). If found, adopt its page ID and update; otherwise set `create_attempted_at`, create, and record the page ID at once. Entries with a page ID are updated directly. This makes retries after a crash, timeout or cancel safe, given a single writer (the sync lock, §6.5) and a query that sees just-created rows (confirmed in the spike, question 17). Trashed rows don't appear in the query; §6.3 handles them.

### 6.3 Failure handling

**Network-level** failures (no response) never mark an entry `failed`: it stays `pending`. **HTTP-level** temporary errors (429, 5xx) mark it `failed` after enough attempts.

| Failure | Handling |
|---|---|
| First connection of the run fails | Abort at once: `offline`, exit 6. |
| Network-level, mid-run | Retry with backoff and jitter. 3 consecutive failures (counted across entries, reset by any success) stop the run: remaining entries stay `pending`, exit 6 with synced/pending counts. |
| 429, 5xx (any status from 500) | Retry the whole entry, `Local ID` lookup included (§6.2), up to 5 attempts. Wait `Retry-After` when Notion sends it, else a full-jitter backoff: a random time below the smaller of 30 s and 1 s × 2^(attempt − 1). No wait after the last attempt; the entry is then `failed` (`rate_limited` / `server_error`) and the run continues. Requests are sequential, so a wait pauses the whole run. The run's first data source check is retried the same way; a network failure on it still aborts at once. Stay under ~3 req/s (question 28). |
| 401 | Abort: token invalid. |
| 403/404 on the entries database | Abort: say which page to re-share. A 404 on creating or updating a row could also be the row itself, so the data source is checked again first: only a missing or trashed data source aborts. |
| 400 on the `Local ID` lookup | Abort: `usage`, exit 2. The query is the same for every entry, so each would fail the same way; usually the `Local ID` property is missing or isn't text. |
| 404 on an entry's task | `blocked` (`task_not_found`); continue. Only a task deleted for good returns 404: a trashed task is accepted and its relation kept, so the entry syncs (question 29). |
| Entry's own row deleted or trashed | `blocked` (`row_missing`), never silently recreated. Updating a trashed page returns 400, not 404, so on a 400 for an entry with a page ID, retrieve the page: trashed is `row_missing`, otherwise `bad_request`. A row deleted for good (trash emptied, or 30 days in the trash) returns 404, the same as a missing task, so on a 404 for an entry with a page ID, once the data source check passes, retrieve the page: a 404 is `row_missing`, otherwise the 404 was the task, `task_not_found`. Matching the page ID in Notion's message was rejected for the same reason as question 19. |
| Other 400 | `blocked` (`bad_request`); continue. |

`--retry-blocked` makes blocked entries pending for this run. For `row_missing` it restores and updates the row in one request (`in_trash: false` plus the properties) by stored page ID; if the page is gone for good, it falls back to the `Local ID` lookup and creates. Otherwise blocked entries wait until edited or re-attached.

Ctrl-C lets the in-flight request finish, saves state and exits cleanly.

**Edits during a sync** aren't lost: an entry is marked `synced` only if its `updated_at` is unchanged since the sync read it; otherwise it stays `pending`.

### 6.4 Output and exit codes

```text
$ tt sync
synced   Local store for time entries   1h 12m
synced   Timer commands                 45m
synced   Code review with Claude        20m
failed   Add retry logic                429 rate limited, will retry next run
failed   Task cache refresh             503 server error, will retry next run
blocked  Old task                       task not found in Notion; run 'tt attach --entry a1b2c3d'
waiting  2 entries without a task

synced 3 · failed 2 · blocked 1 · waiting 2
2 earlier entries still blocked (see 'tt status')
```

One line per entry pushed or not pushed (waiting entries grouped), a summary, and a reminder of entries still blocked from earlier runs.

**Exit 0** if nothing failed or became blocked *in this run*; **exit 1** if something did (including a retried entry that blocks again). Waiting entries and old blocked entries don't count, so a scheduled sync reports a problem once rather than looking broken until it's fixed; `still_blocked` and `tt status` keep it visible. Other codes (4, 5, 6) as in §8.

The JSON form of the same result is the `sync` document in §8.

### 6.5 Sync lock and scheduled sync

Every sync takes an advisory file lock next to the database (the database file's name plus `.lock`, in the data directory, §4) before reading any entry and holds it for the run (the OS releases it if the process dies). If it's held, `tt sync` fails with `sync_busy` (exit 4). Only sync takes the lock.

A cron job or launchd agent running `tt sync --no-input` works as is: it exits 1 once per new problem, and an overlap with a manual sync just exits 4. The tool doesn't install the job.

## 7. Command errors vs sync failures

Command errors are local, immediate and never retried: nothing running, a timer already running, no description or task, an impossible time, a selector that matches nothing or too much, a cancelled picker, a context not yet connected, an unusable database, an entry changed by another command while `edit` was working on it. Notion being unreachable is never an error for `start`, `stop`, `status` or `list`; only `init` and `sync` need it. Codes: §8.

## 8. Agent-friendly interface

Table output is for people and may change. **JSON output (`--output json`) is the contract.**

### Conventions

- One JSON document on stdout, with a top-level `schema_version`, printed compactly on a single line (pipe through `jq` to read it). The examples below are indented for reading only.
- Mutating commands return the resulting entry under `entry`, so no follow-up `list` is needed.
- Each command has a fixed set of keys; inapplicable values are `null`, never missing.
- Timestamps are RFC 3339 UTC; durations are integer seconds, rounded to the nearest second (half away from zero).
- A plural key holds an array (`entries`, `tasks`); a singular key holds one object. Collections are always wrapped in an object, never a bare array.
- `warnings` is an array in every success document, `[]` when empty. Each warning is `{"code", "message", "details"}`; codes are `overlap` (`details.entry_ids`), `stale_timer`, `task_cache_stale` and `order_property_missing` (`details.data_source_id`).
- `list` and `task list` accept `--limit N` and include `truncated`: `true` when more rows matched than were returned, so a script knows it isn't seeing everything. Without `--limit`, every matching row is returned; `N` must be at least 1, else `usage`. Totals still cover every matching row: `list`'s `total_minutes` is the same with or without `--limit`.
- Order is part of the contract: `list` chronological; `task list` by Order, then name (ignoring case), unordered last.

### Entry object

```json
{
  "id": "a1b2c3d4-…",
  "start": "2026-10-12T09:00:00Z",
  "end": "2026-10-12T10:12:00Z",
  "seconds": 4320,
  "minutes": 72,
  "description": null,
  "task": {
    "page_id": "…",
    "short_id": "c8d9e0",
    "name": "…"
  },
  "sync_state": "pending",
  "sync_error": null,
  "deleted": false
}
```

`task` is `null` when unattached; `end`, `seconds` and `minutes` are `null` while running. `minutes` follows §5.

### Task item

Used in `task list` and in the `ambiguous_selector` candidates for a task selector.

```json
{
  "page_id": "3f63b23e…",
  "short_id": "837922",
  "order": 2.3,
  "name": "Write the sync engine",
  "project": {
    "page_id": "3e73b23e…",
    "name": "Time tracker"
  },
  "done": false
}
```

### `sync` document

`results` has one object per entry this run touched: `entry_id`, `state` (`synced`, `failed` or `blocked`), and `error` (`{"code", "message"}`, `null` when synced). Waiting entries aren't touched, so they appear only in the `summary` count. An entry edited during the run is left out: it stays `pending` (§6.3) and its outcome is reported by the next run. `still_blocked` counts entries blocked by earlier runs that this run left alone. An entry's own outcome goes only in its `error`; `warnings` holds notices about the run as a whole, such as a pause for rate limiting.

```json
{
  "schema_version": 1,
  "results": [
    {"entry_id": "a1b2c3d4-…", "state": "synced", "error": null},
    {"entry_id": "b2c3d4e5-…", "state": "synced", "error": null},
    {"entry_id": "c3d4e5f6-…", "state": "synced", "error": null},
    {"entry_id": "d4e5f6a7-…", "state": "failed", "error": {"code": "rate_limited", "message": "429, 5 attempts, will retry next run"}},
    {"entry_id": "e5f6a7b8-…", "state": "failed", "error": {"code": "server_error", "message": "503, 5 attempts, will retry next run"}},
    {"entry_id": "f6a7b8c9-…", "state": "blocked", "error": {"code": "task_not_found", "message": "task not found in Notion"}}
  ],
  "summary": {
    "synced": 3,
    "failed": 2,
    "blocked": 1,
    "waiting": 2,
    "still_blocked": 2
  },
  "warnings": []
}
```

This is the run shown in §6.4, and it exits 1. Per-entry codes are `rate_limited` and `server_error` for `failed`, and `task_not_found`, `row_missing` and `bad_request` for `blocked`. They describe one entry's outcome, never a failed command. A run that ends in exit 6 is a failed command and writes an error document instead (Errors, below).

### Documents by command

| Command | Keys (besides `schema_version`) |
|---|---|
| `start` | `entry`, `stopped` (the entry `--switch` stopped, else `null`), `warnings` |
| `stop`, `add`, `attach`, `edit` | `entry`, `warnings` |
| `delete` | `dry_run`, `action` (`remove` or `tombstone`), `entry`, `removed` (true if removed outright, `null` with `--dry-run`), `warnings` |
| `status` | `running` (entry or `null`), `elapsed_seconds`, `today` (`entries` count, `minutes`), `counts` (`pending`, `blocked`, `waiting`), `connected`, `warnings` |
| `list` | `entries`, `total_minutes`, `truncated`, `warnings` |
| `task list` | `tasks`, `truncated`, `warnings` |
| `sync` | `results`, `summary`, `warnings` (`sync` document, above) |
| `task refresh` | `full`, `refreshed_at` (as stored in `tasks_refreshed_at`), `fetched` (pages Notion returned, including any re-fetched by the overlap), `gone` (tasks this refresh found gone; `null` unless `--full`), `duration_ms`, `warnings` |
| `init` | `context` (`context_id`, `tasks_data_source_id`, `projects_data_source_id`, `entries_data_source_id`, `default_project_page_id`, `property_map`), `waiting` (count of waiting entries), `rollup_steps` (the steps from §5 step 8 as an array of strings, in order; the wording isn't stable), `warnings` |

In `status` and `list`, today's minutes include the running entry's elapsed minutes (same clock reading as `elapsed_seconds`), so the two agree. A timer left running from yesterday isn't part of today; `stale_timer` flags it.

Example, `tt status` before `init`:

```json
{
  "schema_version": 1,
  "running": null,
  "elapsed_seconds": null,
  "today": {
    "entries": 0,
    "minutes": 0
  },
  "counts": {
    "pending": 0,
    "blocked": 0,
    "waiting": 0
  },
  "connected": false,
  "warnings": []
}
```

### Streams, prompts and errors

**Streams.** Data to stdout; diagnostics, warnings and errors to stderr. No colour or spinners when stdout isn't a terminal or `NO_COLOR` is set.

**No prompts** unless stdin and stdout are terminals and `--no-input` isn't set. Otherwise nothing blocks: `--pick` is a usage error, an ambiguous selector fails with its candidates, `delete` needs `--yes`, and every `init` prompt has a flag.

**Errors.** A failed command (exit 2 or above) writes `{"schema_version": 1, "error": {"code", "message", "details"}}` to stderr and nothing to stdout. `code` is stable; `message` isn't. `sync` with exit 1 hasn't failed: it writes its normal document to stdout.

| Exit | Meaning | Codes |
|---|---|---|
| 0 | Success | |
| 1 | `sync` finished, but an entry failed or became blocked in this run | `sync_partial` (not an error document) |
| 2 | Usage | `usage`, `invalid_time`, `confirmation_required`, `cancelled` |
| 3 | Not found or ambiguous | `not_found`, `ambiguous_selector` |
| 4 | State conflict | `timer_running`, `no_timer_running`, `sync_busy`, `entry_changed` |
| 5 | Config, auth, local store, or not connected | `not_initialised`, `no_token`, `access_denied`, `database_too_new`, `database_unusable` |
| 6 | Notion unreachable (no response, the request timed out, or Notion is rate limiting requests) | `offline` |
| 10 | Internal error (no stack traces) | `internal` |

**`details`** is `null` except for:

| Code | `details` |
|---|---|
| `timer_running` | `{"entry": <entry>}` |
| `offline` | `{"synced": n, "pending": n}` from `sync`; `null` from other commands |
| `ambiguous_selector` | `{"selector": "...", "candidates": [...]}`. Candidates are task items for a task selector, entries (`<entry>`) for an entry prefix, `{"page_id", "name"}` for a project name, `{"data_source_id", "name"}` for a database ID, and `{"name"}` for task relations, where the selector is the tasks data source ID |
| `not_found` | `{"selector": "..."}`, or `{"data_source_id": "..."}` when `init` can't find a required task property |
| `not_initialised` | `null`, except when `init` can't reuse the stored Time entries database: `{"entries_data_source_id": "..."}`. If its `Task` relation targets a different tasks database, also `"task_relation_data_source_id"` (what it targets) and `"tasks_data_source_id"` (what it should target) |
| `invalid_time` | `{"input": "..."}` |
| `confirmation_required` | `{"flag": "--yes"}` |
| `database_too_new` | `{"database_version": n, "supported_version": n}` |
| `database_unusable` | `{"path": "..."}` |

Example, `tt start -t 999` when no open task has order number 999 (stderr, exit 3):

```json
{
  "schema_version": 1,
  "error": {
    "code": "not_found",
    "message": "no task matches \"999\"",
    "details": {
      "selector": "999"
    }
  }
}
```

Every command has `--help` with examples.

## 9. Secrets

The Notion token comes only from `NOTION_TOKEN`. It is never a flag (shell history) and never stored in the database or any file. If unset, commands that need it fail with `no_token` (exit 5). Keychain storage is deferred.

## 10. Implementation notes

### Constraints

- Single static Go binary; pure-Go SQLite driver (no cgo); embedded timezone database (`time/tzdata`) so `TT_TIMEZONE` works in minimal containers.
- No optional-value flags (pflag can't take the next argument as their value), so either Cobra or stdlib `flag` works.
- Notion API pinned to `Notion-Version: 2026-03-11`, using data-source IDs and `POST /v1/data_sources/{id}/query` (the old database query endpoint returns 400).
- Behind interfaces, for testing: the Notion client, and a `Clock` (no `time.Now` directly).
- Classify every HTTP error as network-level or HTTP-level in one place; keep the consecutive-failure counter in the sync engine.
- Truncate to the minute in one place: the function that builds the Notion payload.
- `time.Date` doesn't flag non-existent or repeated local times; detect them by converting back and comparing.
- Have the sync engine return a per-entry outcome and count untouched blocked entries separately, so the exit code is a pure function of the counts.

### Tests that must exist

- Two running rows: the second insert fails.
- First run: timing before `init`, then `init` connecting with entries intact.
- Drop mid-create (fake client creates the row, then fails): the next run finds it by `Local ID` and doesn't duplicate.
- Minute truncation: 09:01:50 → 09:01:00; whole minutes unchanged; 31 s, 59 s, 90 s spans; 09:01:59 → 09:02:00 is 1 minute. The fake client rejects any payload with `time_zone`.
- Trashed rows: a 400 on a trashed page is `row_missing`; `--retry-blocked` restores and updates in one request; trashing a trashed row succeeds (the fake returns 400, then the retrieve shows `in_trash`).
- `HH:MM` on both DST change days.
- A second `tt sync` while one holds the lock exits 4 without reading entries.

## 11. Decision log and open questions

Numbers are stable IDs (Notion task comments cite them). 10, 11 and 13 moved to [DESIGN-LATER.md](DESIGN-LATER.md).

### Open questions

- **2.** A selector matching nothing is an error even if the task was created seconds ago and the refresh timed out. Revisit if annoying.
- **6.** How often to run a full task refresh, to notice deleted tasks.
- **7.** What bumps `schema_version`, and whether to publish JSON schemas per command.
- **8.** Short IDs are relative to the cache and may lengthen; scripts should store full page IDs.
- **9.** Overlaps are allowed with a warning; rejecting them without `--force` would stop double counting at the cost of friction. Revisit after real use.

### Resolved

- **1.** `init` can create the `Minutes` formula and a rollup via the API (spike, 13 Oct). v1 creates the formula and prints rollup steps.
- **3.** Stale-timer threshold fixed at 12h in v1.
- **4.** Notion truncates dates to the minute, so the CLI truncates first and derives `minutes` from the truncated ends (spike). Rejected: the CLI writing minutes (Notion should compute totals) and nearest-minute rounding (the two would disagree). Never send `time_zone`.
- **5.** UTC storage; system zone or `TT_TIMEZONE`; `HH:MM` is today only. Still to test: `list` boundaries on DST days.
- **12.** `--task` always takes a value and the picker is a separate `--pick`, because pflag optional values don't consume the next argument (`--task 4.1` would make `4.1` the description).
- **14.** The first migration creates the context local-only; `init` connects it in place.
- **15.** `sync` exits 1 only for problems new in that run, so scheduled syncs don't stay red.
- **16.** The context lives in SQLite with the entries; no config file.
- **17.** Query-after-create is consistent (40 creates, no misses or duplicates in the spike), so there's no post-sync duplicate check. Editing a trashed page returns 400; trashed pages don't appear in `Local ID` queries.
- **18.** Network failures are counted per attempt; 3 in a row stop the run with entries left `pending` (exit 6); `failed` is only for persistent 429/5xx.
- **19.** Trashing isn't idempotent in Notion: trashing an already-trashed page returns 400 `validation_error` ("Can't edit block that is archived"), while retrieving it returns 200 with `in_trash: true` (probed 10 Nov on `2026-03-11`). So a trash that gets a 400 retrieves the page, the same request an update makes on a 400 (§6.3): trashed is success, otherwise `bad_request` (§6.1). Rejected: matching the error message (`validation_error` covers many failures, and the wording isn't a contract), and retrieving before every trash (an extra request on every trash to handle the rare repeat).
- **20.** The data directory follows XDG: `$XDG_DATA_HOME/tt` on any OS, else `%LOCALAPPDATA%\tt` on Windows (local, not roaming, because a database shouldn't sync between machines) and `~/.local/share/tt` elsewhere. It's always the directory holding the database, and each database gets its own lock file beside it, so two databases never share a lock. An empty `TT_DB` is an error, not a request for the default, and a `TT_DB` path's parent must already exist. Rejected: a visible `~/tt` (clutters the home directory) and `~/Library/Application Support` on macOS (awkward to type, and developer CLIs commonly use XDG there).
- **21.** Migrations run with goose, so `schema_migrations` has goose's layout (§4) rather than `(version, applied_at)`, and files are numbered sequentially rather than by timestamp. Goose doesn't re-check the version inside each migration's transaction, so concurrent first runs are serialised with a lock file instead ([#9](https://github.com/aims519/timetrack-notion/issues/9)). Rejected: a hand-written runner (more code to own for no v1 gain) and idempotent migrations (goose would still record a version twice).
- **22.** `init` takes database IDs, not data-source IDs, because a database ID is in the database's URL and easy to find, while a data-source ID is buried in Notion's settings. `init` resolves each to its data source, and `contexts` stores the data-source IDs (§4), since queries go through data sources (§10).
- **23.** A tasks or projects database with more than one data source fails with `ambiguous_selector` (exit 3), listing them as candidates (§5, §8). Notion marks no data source as primary and doesn't document an order, so taking the first could silently read the wrong tasks. The code is `ambiguous_selector` rather than `usage` because the command is well formed and the ID matches several things. A way to choose one is deferred ([DESIGN-LATER.md](DESIGN-LATER.md) §11); adding it later doesn't change this error. Rejected: choosing by name or schema (a guess when sources are similar), and telling people to reduce the database to one source (other views or people may depend on them).
- **24.** `init` detects the task properties rather than asking for them, and only order is optional (§5). Titles aren't mapped, because every data source has exactly one, so a page's title can be found by type and renaming it changes nothing. Without `Order` the tool still shows correct information, so it warns; without `Done`, finished tasks would look open with nothing to show it afterwards, so it fails, and because this happens before anything is created, re-running after adding the property is enough. A database that tracks completion with a `status` property needs a `Done` checkbox added. A tasks database can have several relations to projects, and the schema gives no order to choose by, so the name `Project` breaks the tie and anything else fails rather than guessing. The code is `not_found` rather than `usage` because the command is well formed and it's the property that's missing. Rejected: warning for a missing `Done` (the warning appears once, the wrong list stays), and flags or prompts to name each property (more to build for a case that may not come up).
- **25.** `init` knows the Time entries database exists because `entries_data_source_id` is stored. `--parent-page` is only needed to create the database and is ignored otherwise; it isn't stored, because nothing else uses it. With no stored ID and no flag, `init` fails with `not_initialised` before the refresh, so a forgotten flag doesn't cost one. A stored database is looked up before the refresh too. A 404, a trashed database, or a `Task` property that's missing, isn't a relation or targets a different tasks database all stop `init`, which never creates a replacement: a 404 may only mean the database was un-shared, and a second database would split the rows already synced. Two limitations are accepted for v1. Moving to a different tasks database has no supported route, because the stored database's `Task` relation can't follow it. And a create that succeeds but isn't saved, because the local save failed or the response never arrived, leaves a stray empty database that the next run doesn't find, which can be deleted by hand. Rejected: creating a replacement automatically (strands synced rows), and finding a stray database by title with `POST /v1/search` (a guess when several share the name).
- **26.** `init` creates the `Task` relation with `dual_property: {}`, so Notion chooses the name of the matching property on the tasks database. Setting it with `synced_property_name` would let the rollup steps give the exact name, and Notion's request schema lists that field, but a manual test of the create request returned a 400. Nothing depends on the name, and a rollup set up by following the steps worked, so the steps describe the relation instead.
- **27.** An entry prefix that matches several entries fails with `ambiguous_selector`, listing them as entries (`<entry>`, as in `timer_running`), rather than as bare IDs (§3, §8). Every other candidate list holds objects, and an object can gain fields without breaking scripts where a string can't. The start and description, not the ID, are what tell one entry from another. A clash needs two IDs sharing their first 7 hex characters, so it's rare, but a longer prefix always resolves it. Rejected: bare ID strings (the only candidate list that isn't objects, and a breaking change to extend), and choosing the most recent match (a typo would silently edit the wrong entry).
- **28.** A 429 or 5xx retries the whole entry, not just the request that failed, so each attempt runs the `Local ID` lookup again: a create that seemed to fail may have succeeded (§6.2). Retries stop at 5 attempts, with no wait after the last, since nothing follows it. `Retry-After` is honoured as sent. Without it, and always for a 5xx, the wait is full jitter: a random time below the smaller of a 30 s cap and a 1 s base doubled each attempt, so the four waits are at most 1, 2, 4 and 8 s and an entry gives up within about 15 s. Full jitter is the usual default because it spreads retries out rather than repeating them in step. A 5xx is any status from 500, so 502, 503 and 504 are retried like 500. Other internal errors, such as a response that can't be parsed or a store failure, aren't retried, because they would fail the same way again. A cancel during a wait stops the run at once, leaving the entry `pending`. Rejected: retrying only the failed request (a retried create without the lookup can duplicate the row), fixed waits (retries line up with whatever caused the limit), and retrying every internal error (a broken store or payload only adds waiting).
- **29.** Notion accepts a relation to a trashed task: updating an entry whose task is in the trash returns 200, and the row's `Task` looks empty because Notion hides relations to trashed pages, but the relation is kept and restoring the task brings it back. A task deleted for good returns 404 (both probed 14 Dec). So a trashed task isn't an error, and only a task deleted for good is `task_not_found` (§6.3). This matches a task trashed after its entries synced, which `tt` can't see anyway, and `tt task refresh --full` finds trashed tasks, so `start` and `attach` stop offering them. Rejected: retrieving the task before every create or update (an extra request per entry, for a state Notion treats as valid), and checking the update's response for the relation (Notion keeps it, so there's nothing to detect).
- **30.** `list --task` has no picker: an ambiguous selector always fails with its candidates, even in a terminal. `list` only reads, so running it again with one of the IDs shown costs little, and `task list --project` already fails the same way. Its order numbers always match done tasks, because `list` is about past work and a task's time is often wanted once it's done. The cost is that an order number shared by a done and an open task is ambiguous. Rejected: prompting as `start` and `attach` do (a cancel path and a prompt for a read), and an `--all` flag (one more thing to remember for the usual case).
- **31.** `edit` reads the entry, checks the changes against it, then writes them only if the entry's `updated_at` hasn't changed since the read, the same guard sync uses (§6.3). Otherwise nothing is written and it fails with `entry_changed` (exit 4, `details` null); running it again checks against the new state. The code names what happened, as `timer_running` and `sync_busy` do, rather than the exit-4 category, and covers an entry deleted in between as well as one changed. Two commands rarely run at once, but without the guard a `stop` in another terminal between the read and the write would be silently undone. Rejected: last write wins (quietly reverses the other command), retrying automatically (the change was checked against a state that no longer exists), and the names `state_conflict` (the category's name, so it says nothing specific), `entry_updated` (reads like a success) and `edit_conflict` (ties the code to `edit`, when other commands that read then write an entry would want it too).
