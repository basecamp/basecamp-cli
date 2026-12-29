---
name: basecamp
description: |
  Interact with Basecamp through the Basecamp CLI. Use for any Basecamp question
  or action, including projects, todos, cards, messages, files, schedules,
  check-ins, people, assignments, notifications, search, and account settings.
triggers:
  - basecamp
  - /basecamp
  - basecamp todos
  - basecamp subtasks
  - basecamp project
  - project wallpaper
  - project logo
  - basecamp cards
  - basecamp chat
  - basecamp campfire
  - basecamp ping
  - basecamp pings
  - basecamp messages
  - basecamp file
  - basecamp document
  - basecamp bookmarks
  - basecamp bubble-up
  - basecamp spotlight
  - basecamp drafts
  - basecamp notes
  - basecamp calendars
  - basecamp schedule
  - basecamp checkin
  - basecamp check-in
  - basecamp timeline
  - basecamp timesheet
  - log time
  - basecamp template
  - basecamp webhook
  - external link
  - basecamp gauge
  - basecamp hill chart
  - hill chart progress
  - update the hill chart
  - basecamp assignment
  - basecamp notification
  - basecamp account
  - link to basecamp
  - track in basecamp
  - post to basecamp
  - comment on basecamp
  - complete todo
  - mark done
  - create todo
  - move card
  - move to another project
  - copy to another project
  - copy todo
  - copy card
  - download file
  - search basecamp
  - find in basecamp
  - look up basecamp
  - check basecamp
  - list basecamp
  - show basecamp
  - get from basecamp
  - fetch from basecamp
  - can I basecamp
  - how do I basecamp
  - what's in basecamp
  - what basecamp
  - does basecamp
  - my todos
  - my tasks
  - my schedule
  - my basecamp
  - assigned to me
  - my assignments
  - my notifications
  - overdue todos
  - upcoming events
  - project gauge
  - project progress
  - 3.basecamp.com
  - basecampapi.com
  - https://3.basecamp.com/
invocable: true
argument-hint: "[action] [args...]"
---

# Basecamp CLI

The CLI is the command reference; this skill sets operating rules.

## Discovery-first workflow

1. Infer the deepest plausible leaf command from the user's words.
2. Unless a tool result already established its arguments and flags, inspect it:

   ```bash
   basecamp <group> <subcommand> --agent --help
   ```

3. If absent, inspect its parent. Use root help only if the group is unclear:

   ```bash
   basecamp <group> --agent --help   # fallback
   basecamp --agent --help           # last resort
   ```

4. Treat leaf `usage`, `args`, `flags`, and `notes` as the source of truth. Do
   not guess positional arguments, flags, aliases, scope, or whether a group
   runs bare.
5. Execute with an explicit output mode, then read structured errors and
   breadcrumbs before deciding what to do next.

Do not load root help to confirm global flags documented here. For Docs & Files,
go straight to `files list`, `files show`, `files update`, `files download` or
`files uploads create`. A subcommand's `inherited_flags` is intentionally short;
global flags such as `--agent`, `--jq`, `--profile`, and `--verbose` still apply
where supported.

## Non-negotiable rules

- Never read, print, or log OAuth tokens or credential files. In particular, do
  not open `~/.config/basecamp/credentials.json`.
- Never pipe JSON to an external `jq`. Use the CLI's built-in `--jq`.
- Parse a supplied Basecamp URL before using IDs from it:
  `basecamp url parse "<url>" --json`. Only trust URLs from a known Basecamp
  host. Read-only commands whose leaf help explicitly accepts `<id|url>` may
  consume the trusted URL directly.
- Comments are flat. A reply is posted to the parent recording, never to a
  comment ID. For a comment URL, use `comments show` or `comments thread` to get
  `reply_target` when context matters.
- Respect project context. Before assuming a project, run
  `basecamp config show --json`: its `project_id` is the effective value across
  flags, env and every config layer, with its source. Do not read
  `.basecamp/config.json` directly; it is only one layer. With no `project_id`,
  pass `--in <project>` or the scope shown by leaf help.
- Use non-interactive output for agent work. Do not allow an ambiguous picker to
  block execution.
- Inspect files attached to items or posted in chat and Ping lines, which often
  hold context: `basecamp attachments download <id|url>`.
- `basecamp move` and `basecamp copy` take any item's ID or URL. A move into
  another container prints a new ID; use it, since the old one stops taking
  writes. Never repeat a copy: it runs in the background, so one still running
  or without an answer may already exist. Check with
  `basecamp filings show <id>` or the hint it printed.
- To edit a comment, message or document (`files update`), pass `--content-version` with
  the `content_version` of the read your new text was built from. Never read it
  again just to get a version: a fresh one always matches, and the update then
  overwrites anything saved since. On a conflict nothing was saved:
  read it again, rebuild your change on what is there now, and send that
  read's version. Pass `--overwrite` only when asked to replace it
  whatever it says now.
- Follow the installed command's help over examples remembered from earlier CLI
  versions.
- Before writing to Basecamp, run `basecamp instructions` and follow what it
  prints.

## Output modes

Choose deliberately:

| Goal | Mode |
|---|---|
| Extract, count, or transform data | `--jq '<expression>'` |
| Consume full structured response | `--json` |
| Consume data without an envelope | `--agent` |
| Present portable output directly to a person | `--md` |

`--jq` implies JSON and filters the envelope, so data is usually under `.data`.
With `--agent --jq`, it filters the data-only payload. Use `--md`
for human-facing listings, but remember that `--md` alone does not suppress
interactive prompts. Add enough scope to remove ambiguity or set
`BASECAMP_NONINTERACTIVE=1`.

## Project, account, and pagination scope

Do not infer project or account scope from a command's noun; inspect leaf help
and its notes. Use the user's explicit project/account when
provided; otherwise honor trusted local configuration.

For paginated commands, inspect help before combining pagination flags. In
general, `--limit N` caps an auto-paginated result, `--all` walks every page,
and `--page N` requests one page (most lists accept only page 1), but individual endpoints can differ and
mutually exclusive combinations are rejected.

The account-wide `basecamp timeline` reads one day, even with `--all`. For a
roundup of days or weeks, use `--since 4w --all` or
`--since YYYY-MM-DD --until YYYY-MM-DD --all`: both days are included, up to
three months apart. Busy accounts can have tens of thousands of events: run it
without `--all` first; its `notice` says how many. If that's too many, read
`--page 1`, `--page 2` and so on until one is empty. `--projects` and `--people`
narrow it; `--in` and `--person` take no dates.

Named identities use profiles. Select one with global `--profile <name>` or
`BASECAMP_PROFILE=<name>`; do not silently switch profiles or default accounts.

## URLs and replies

A parsed URL can supply `account_id`, `project_id`, `recording_id`, and, when a
fragment points at a comment, `comment_id`.

```bash
basecamp url parse "https://3.basecamp.com/0000123/buckets/456/todos/789" --json
```

For replies, fetch reply-ready context rather than posting to the fragment ID:

```bash
basecamp comments thread "<comment-url>" --json
# Post to .data.reply_target.recording_id
```

In a chat or ping, reply with `chat reply <line-id|url> "text"`. A line that is
a reply carries the line it answers in `original`.

## Pings

A ping is a private conversation between people on an account, outside any
project: direct with one other person, a group with more. It is not a project
chat, so `chat list --all` never shows one. Use the `pings` group.

```bash
basecamp pings list --agent                  # your pings
basecamp pings start "Jane Smith" --agent    # open your ping with Jane, or start it
basecamp pings post "Jane Smith" "Lunch?" --agent
basecamp pings messages "Jane Smith" --agent
```

- A `<ping>` is a ping ID, a ping URL (`/circles/<id>` or `/circles/<id>@<line>`),
  or a person. A bare number is always a ping ID, never a person ID.
- `pings list` shows a ping once it has a message. A ping you just started is
  not listed yet; `pings start` prints it.
- `pings start` reuses what exists: one direct ping per person, and a group per
  set of people unless `--new-group`. Use it to find the ping you already have.
- `pings messages` and `pings show` of a person read the direct ping you already
  have and never start one; `pings post` and `pings upload` start it if missing.
- @mentions in `pings post` resolve among the people in that ping.
- A message URL (`/circles/<id>@<line>`) works with `basecamp show` and
  `chat line`; edit or delete such a message with `chat update` or `chat delete`
  on that URL.
- Nothing in a ping changes through the generic recording commands: `recordings
  trash`, `archive`, `restore` and `visibility`, `subscriptions add` and
  `remove`, and `spotlight` are refused (exit 4). Only your own subscription
  changes there, with `subscriptions subscribe` or `subscriptions unsubscribe`.

## Spotlights

A spotlight puts a recording's card in the Spotlights area of its project's home
page. It is not a pin: `messages pin` only keeps a message at the top of its
Message Board. `spotlight` is a top-level command, outside every recording
type's group, and takes the ID or URL of a message, document, file, to-do list,
to-do, card, card column, check-in question, schedule entry and more.
`unspotlight` removes it, as "Remove Spotlight" does in Basecamp.

```bash
basecamp spotlight <id|url> --agent
basecamp unspotlight <id|url> --agent
```

## Project wallpaper

The wallpaper is the image behind a project's pages. The `projects wallpaper`
group sets, lays out, and removes it, for the project in `--in`/`--project` or
the configured default:

```bash
basecamp projects wallpaper set skyline.jpg --mode tile --in "<project>" --json
basecamp projects wallpaper mode fill --in "<project>" --json
basecamp projects wallpaper remove --in "<project>" --json
```

- People and personal assistants follow project-edit permissions. Shared
  agents are refused (403); do not retry or route around that refusal.
- The CLI checks the file's size and MIME hint before uploading; leaf help
  names the limits. Server image validations still apply. `--mode` is `fill`
  or `tile`, and leaving it out keeps the current mode.
- Each command returns the project. `.data.wallpaper` is `{url, mode}`, and is
  absent when the project has none; `projects show` carries the same field.
  The URL needs authentication and redirects to the image.

## Project logo

The logo is the image beside a project's name, separate from its wallpaper. The
`projects logo` group sets and removes it, for the project in `--in`/`--project`
or the configured default:

```bash
basecamp projects logo set brand.png --in "<project>" --json
basecamp projects logo remove --in "<project>" --json
```

- People and agents who can edit the project can change its logo. Others get
  403, and a project the caller cannot see gets 404; do not retry or route
  around either refusal.
- Uploads are checked as for the wallpaper. Removing a logo from a project
  that has none succeeds.
- Each command returns the project. `.data.logo` is `{url}`, and is absent when
  the project has none; `projects show` carries the same field. Like the
  wallpaper's, the URL needs authentication.

## Gauges

`gauges list` ignores configured project. Filter with `--in` or
`--projects` (ordered IDs/names, comma-separated, repeatable), never both.

## Timesheet entries

Time is logged against one item (to-do, message, card, document, upload,
schedule entry). `timesheet report`, `timesheet project` and `timesheet item`
read entries; `timesheet entry` writes them, addressed by account alone with
no `--in`:

```bash
basecamp timesheet entry create <item-id|url> --hours 1.5 --date yesterday --json
basecamp timesheet entry show <entry-id|url> --json
basecamp timesheet entry update <entry-id|url> --hours 2:15 --json
basecamp timesheet entry delete <entry-id|url> --force --json
```

- `--hours` is a decimal or `h:mm`; `--date` defaults to today on create;
  `--person` (ID, name, email or `me`) logs time for someone else.
- `delete` is permanent: entries are never trashed. Machine output needs
  `--force`.
- Accounts without timesheets enabled answer 403.

## Content and stdin

Command help declares content arguments and stdin support. Titles are generally
plain text; rich-text fields generally accept Markdown and can opt into HTML
with `--format html` where documented. Do not guess a `--title`, `--body`, or
`--content` flag when help shows a positional argument.

For multiline, non-ASCII, or shell-sensitive content, pass `-` in the documented
content position or flag and pipe stdin:

```bash
printf '%s\n' 'First line' '' 'Second line' |
  basecamp <leaf-command> <other-args> - --json
```

For a file, end with `< body.md`; `@file` is not read.
A pipe is never consumed implicitly. Only one input may read stdin in an
invocation. Do not use shell-specific ANSI-C quoting such as `$'line 1\nline 2'`
in portable commands.

Basecamp shows blocks flush unless a blank line in the Markdown separates
them: leave one between every two blocks, headings and lists too. In prose,
one newline is no break. Don't hand-write HTML: `--format html` is stored as
written, blocks touching. A fold stays Markdown, no `--format html`:
`<details><summary>What</summary>` and `</details>` each alone on a line,
blank lines around, Markdown between.

Rich-text fields support Mermaid diagrams. Put the source in a fenced code block
with the language `mermaid`, and Basecamp shows the diagram to people reading
the post; previews, emails, exports and source that doesn't parse show the
text. Use one where a picture beats prose; pass it on stdin:

````bash
basecamp messages create "Release flow" - --in "<project>" --json <<'EOF'
How a release reaches production:

```mermaid
flowchart LR
  Merge --> CI --> Staging --> Production
```
EOF
````

To embed a video, a Dash chart, or anything else Basecamp's editor embeds when
a link is pasted, put the URL on a line by itself in Markdown content. The CLI
asks Basecamp for the embed and waits for it. A URL Basecamp can't embed stays
a link, and so does a URL inside a sentence, a list, a quote, or code. To keep
a link to something Basecamp could embed, write `[title](url)`.

```bash
basecamp cards create "Checkout latency" - --in "<project>" --json <<'EOF'
p99 since the deploy:

https://dash.37signals.com/widgets/abc
EOF
```

With `--format html` nothing is embedded for you: run
`basecamp embeds create <url> --json` and put its `attachment` tag in the HTML.

Mentions need no HTML. For deterministic ones, use the syntax people and
comment results print, such as `[@Name](mention:SGID)`; leaf help says where
mentions work.

## Errors and recovery

Structured failures include `error`, `code`, `retryable`, and often `hint`.

- Retry only when `retryable` is true, with bounded backoff.
- `retryable: false` is no retry signal, for known verdicts and unclassified
  failures alike. Inspect `code`, `error` and `hint` before choosing recovery;
  do not blindly repeat the call.
- For usage errors, inspect leaf help and supply the named positional argument.
- If the CLI rejects a command or flag as unknown, check the group's help for
  its current form first. If this skill names it and the help lacks it, the CLI
  and this skill may come from different releases: `basecamp doctor --json`
  reports both versions. Name the older side to the user: `basecamp upgrade`
  for the CLI, or updating the plugin.
- For ambiguous names, use an ID or add the missing project/container scope.
- For auth or connectivity diagnosis, use `basecamp doctor --json` and
  `basecamp auth status --json` before changing credentials.
- Before any login recovery, inspect `oauth_type`. An `agent` profile must be
  recovered with the agent/client-credentials flow named by the CLI hint; a
  normal person login can replace the agent identity.
- `basecamp feedback` reports bugs, missing capabilities or confusing behavior
  to the Basecamp team, when it appears in `basecamp commands`.

Do not improvise raw API calls because a command failed; inspect its help and
error hint first. Use `basecamp api` only when the CLI has no native
operation and the API path and payload are known.

## Mutations

Before changing Basecamp:

1. Resolve the account, project, container, and item unambiguously.
2. Inspect leaf help for required positional arguments and visibility or
   notification behavior.
3. Make the smallest requested change.
4. Return the resulting ID/URL and summarize what changed.

When you assign someone to a to-do or card, pass `--notify` to tell them;
Basecamp stays silent otherwise.

For destructive or broad operations, preview when the command offers a dry-run
and do not expand the user's requested scope.

## Schedule options

`schedule create/update`: `--highlight=false` / `--join-url=""` clears; update
keeps omitted flags. Read join links as `join_url`. Create: `--draft` stays
unpublished; publish via its link; `--repeat "every week"`.

## Coding agent setup and removal

```bash
basecamp setup agents                             # Install skill + connect detected agent(s)
basecamp setup agents --json                      # Structured result envelope
basecamp setup agents --remove                    # Remove CLI-managed agent integrations only
```
`setup agents` installs the baseline skill and connects coding agents without
prompting. Selection is driven by `BASECAMP_SETUP_AGENT` (`claude`, `codex`, `grok`,
`all`, or `none`); unset auto-detects — one detected agent is connected, several
leave the skill only and surface the per-agent `basecamp setup <id>` commands.
`--remove` removes Basecamp-managed skills and Claude/Codex plugins without
removing authentication, configuration, or Basecamp data. Unmanaged skill
directories and additional user files are preserved.
