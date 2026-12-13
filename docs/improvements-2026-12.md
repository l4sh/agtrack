# agtrack improvements, December 2026

One spec for a batch of changes collected from daily use of agtrack 2.1 by agents and by the
human reviewing their specs: project resolution, specs that do not need a commit, spec export,
spec lifecycle, the review viewer (comment scope, resolving, keyboard, command palette), CLI
ergonomics, notes and handoffs, and a few output and `doctor` fixes.

Each numbered section is one unit of work and can be linked to its own task. Section 16 lists
the open questions; each has a default that approval accepts. Section 17 gives the build order.

**Non-goals.** No hosted or multi-machine mode; no editing of spec prose inside the viewer;
no change to how the capability token or the localhost binding works; no new runtime
dependency (the viewer stays vanilla JS with no build step, the binary stays pure Go).

**Examples in this document are invented** (`acme/shop`, `acme/api`, spec `auth`).

<!-- agtrack:id project-resolution-the-repo-you-stand-in-wins -->
## 1. Project resolution: the repo you stand in wins

### Problem

An unqualified write (`task add` without `-p`) resolves its project in this order today:
`-p` → the actor's pin → the project linked to the cwd's git `origin` → error
(`internal/store/scope.go`, `defaultProject`). The pin is keyed by `AGTRACK_ACTOR` only. Every
session of the same model shares one actor name, so one session's `project use` silently
redirects another session's writes. Observed failure classes:

- An agent standing in the checkout of `acme/shop` files a task into `acme/api`, because a
  session of the same model pinned `acme/api` earlier.
- `resume` reports one project and an unqualified `task add` in the same directory files into
  another.
- A shell whose cwd was reset to a directory outside any repo writes into a stale pin with no
  warning.
- A worktree of one project resolves to a different project through an old pin.

The failure is silent and corrupts the store: the misfiled task looks normal until someone
notices it in the wrong list.

### Design

One resolver, used by every command that needs a project and has none given — writes, `resume`,
`next`, `info`, `check`, `rules`, `notes`, `lessons`:

```mermaid
flowchart TD
  A[command needs a project] --> B{-p given?}
  B -- yes --> R1[that project]
  B -- no --> C{cwd in a git repo whose origin<br/>is linked to exactly one project<br/>in scope?}
  C -- yes --> R2[cwd project]
  C -- no --> D{session pin set<br/>and younger than pin.ttl?}
  D -- yes --> R3[session pin]
  D -- no --> E{actor pin set<br/>and younger than pin.ttl?}
  E -- yes --> R4[actor pin]
  E -- no --> X[error: pass -p or run project use]
  R2 -. pin disagrees .-> W[stderr: pin ignored, using cwd project]
  R3 -. cwd repo exists but is unlinked .-> W2[stderr: writing to pinned project from an unlinked repo]
  R4 -. same .-> W2
```

- **The cwd repo wins over any pin.** A pin is a convenience for working outside a repo; it
  never overrides the repo the agent is standing in. When a pin exists and disagrees, the
  command prints one line on stderr: `note: pinned project acme/api ignored; this repo is
  linked to acme/shop`.
- **Pins are per session.** `project use` writes `current_project:<actor>:<session>` when a
  session id is known (`AGTRACK_SESSION` or the harness's own), and the actor-wide key only with
  `project use --sticky` or when no session id exists. Existing actor-wide pins keep working
  as actor pins.
- **Pins expire.** `config set pin.ttl 12h` (default 12h, `0` disables); an expired pin is
  ignored with a stderr note naming the command to renew it. A pin's age is the time since it
  was set or last used by a write of the same session.
- **Unlinked repo plus a pin** (the cwd is a git repo with an origin that no project links):
  the write proceeds into the pin with the stderr warning, unless `config set
  project.unlinked_repo refuse` (exit 1, message names `project repo add`). See open question Q1.
- `-c <context>` keeps its current meaning: a named context is never overridden by a pin
  elsewhere.
- **Every answer names its source.** `resume`, `info` and `-f json` outputs gain
  `project_source`: `flag`, `cwd`, `session-pin`, `actor-pin`. Plain `resume` prints it:
  `project   acme/shop (cwd repo)`.
- `task add` and every other create echo the project they wrote into on stderr when it came
  from a pin (`→ filed in acme/api (session pin)`), so a misfile is visible at once.

### Acceptance

- With a pin on `acme/api` and the cwd in a checkout linked to `acme/shop`, `task add x`
  files into `acme/shop` and prints the pin note.
- Two sessions of the same actor pin different projects; each one's unqualified writes go to
  its own pin.
- `resume` and `task add` in the same directory always agree; a test runs both and compares.

<!-- agtrack:id specs-without-a-commit -->
## 2. Specs without a commit

Two changes: file specs no longer need a clean working copy, and a spec can live in the store
with no file at all.

### 2.1 File specs import the working copy

- `spec add` and `spec sync` import the file as it is on disk, committed or not. `--force`
  stays accepted (hidden) for old scripts and does nothing.
- A revision records `git_commit` and `git_blob` only when the file is clean at HEAD; otherwise
  it is marked **uncommitted** (`spec_versions.uncommitted = 1`). `spec status`, `spec toc`
  and the viewer's revision label show it: `r7 (uncommitted)`.
- Pin write-back keeps its existing guard (the file on disk must still match the head
  revision, or the write is refused with "file has changed since vN"), and it works on an
  uncommitted file.
- An uncommitted revision can be approved; the approval records that it was uncommitted, and
  `spec status` shows `approved r7 (uncommitted)`. `config set spec.require_commit true`
  restores the old refusal for teams that want every revision to be a commit.
- `spec watch` / `spec await` are unchanged; the repo's own rules about committing specs stay a
  matter for the agent instructions, not the tool.

### 2.2 Stored specs: no file

- `spec add --stored <slug> -p <project> [--title T] [--from FILE|-]` creates a spec whose
  prose lives only in the store. Without `--from` it starts with a one-line title heading.
- `spec sync <spec> --from FILE|-` imports a new revision of a stored spec. `spec sync` on a
  stored spec without `--from` is a usage error that says so.
- Pins of a stored spec live in the store only; nothing is written anywhere. `spec export`
  (section 3) writes them into the output so an exported file round-trips through
  `spec add`.
- `spec mv <spec> <path>` (section 4) turns a stored spec into a file spec by writing the file
  (refusing to overwrite) and recording its path; `spec mv <spec> --stored` turns a file spec
  into a stored one (the file is left in place, untouched).
- Schema: `specs.storage TEXT NOT NULL DEFAULT 'file' CHECK(storage IN ('file','stored'))`.
  A stored spec has `source_path` and `repo_root` NULL.
- Limits: a revision body is capped at 4 MiB for stored and file specs alike (today there is no
  cap); a larger input fails with exit 1 and the size.

The viewer shows "stored in agtrack" beside the revision label for a stored spec.

<!-- agtrack:id download-the-spec-markdown -->
## 3. Download the spec markdown

- **CLI:** `spec export <spec> [--rev N] [-o FILE] [--no-pins] [--force]`. Default: the head
  revision to stdout, byte for byte as imported. `-o` refuses an existing file without
  `--force`. `--no-pins` drops the `<!-- agtrack:id … -->` lines. For a stored spec the pin
  lines are generated from the store at their headings.
- **Viewer:** a "Download .md" button in the sheet header (also in the palette and on `d`).
  It downloads the revision on screen (head, or the revision being viewed in a diff) as
  `<slug>-r<N>.md`.
- **API:** `GET /api/spec/{spec}/markdown?rev=N&pins=0|1` returns `text/markdown;
  charset=utf-8` with `Content-Disposition: attachment; filename="<slug>-r<N>.md"`. The file
  name is built from the slug, already restricted to `[a-z0-9-]`, and the revision number
  only — never from the title. Same authentication as every other API call (token header or
  the SameSite=Strict session cookie). The page fetches it with the token header and saves it
  through a blob URL.

Exporting with open comments inlined is out of scope; see Q4.

<!-- agtrack:id spec-lifecycle-move-retire-spec-level-notes -->
## 4. Spec lifecycle: move, retire, spec-level notes

- **`spec mv <spec> <new-path> [--repo-root DIR] [--project P]`** relocates a spec and keeps
  its slug, revisions, anchors, notes, approvals and task links. The file must exist at the new
  path; if its content differs from the head revision, the move imports it as the next
  revision (as `spec sync` would). `--project` moves the spec to another project; the slug must
  be free there (exit 4 otherwise, naming `--slug NEW`).
- **`spec relocate --from-root OLD --to-root NEW`** rewrites `repo_root` for every spec under a
  directory that was renamed or moved, in one transaction, and prints each spec it moved.
- **`doctor`** gains `spec_missing_file`: a file spec whose file no longer exists at
  `repo_root/source_path`, suggesting `spec mv` or `spec relocate`.
- **`spec retire <spec> [--superseded-by <spec>] [--note TEXT]`** sets the spec to
  `superseded` (with a successor) or `archived` (without); both states already exist in the
  schema and are unused. A retired spec is hidden from `spec ls` (shown with `--all`), its
  viewer shows a banner linking the successor, and writes to it (`note`, `link`, `sync`,
  `approve`) fail with exit 4 naming the successor. Reads work. `spec unretire <spec>` reverses
  it.
- **Spec-level notes:** `spec note <spec> "body"` (a spec ref without `#section`) writes a note
  on the spec itself (`target_type = 'spec'`, already allowed by the schema). The viewer's
  "Comment on the whole spec" uses the same path (section 5).

<!-- agtrack:id viewer-comments-with-a-wider-scope -->
## 5. Viewer: comments with a wider scope

Today a comment must quote text inside one section; a selection that crosses a heading is
refused ("Select text within a single section."). A comment can now take one of five scopes:

| Scope | Anchored to | How it is made in the viewer |
|---|---|---|
| `quote` | one section plus the quoted text (today's behaviour) | select text inside one section, `c` |
| `section` | one section's own body | section menu or `c` with a focused section and no selection |
| `subtree` | a section and every section under it | widen from `section` in the dialog |
| `range` | a first and a last section, plus the quoted text | select across sections, `c` |
| `spec` | the whole spec | `C`, palette, or widen in the dialog |

- The comment dialog shows the scope as a row of chips; the chip that matches how the dialog
  was opened is preselected, and the human can widen it (quote → section → subtree → spec, or
  range → spec). Narrowing back to the original selection is allowed; anything else would
  invent a quote.
- **Schema:** `notes.scope TEXT CHECK(scope IN ('quote','section','subtree','range','spec'))`
  and `notes.span_anchor_id INTEGER REFERENCES spec_anchors(id)` (the last section of a
  range). Existing rows are back-filled: `quote` where a quote exists, `section` otherwise,
  `spec` for `target_type = 'spec'`.
- A range pins both its first and last section. It is orphaned when either end is orphaned.
- The quote of a range is capped at 4 KiB; a longer selection keeps its first and last 2 KiB
  joined by `…` and is still anchored by its two sections.
- **Display:** a card labels its scope — `§2.1`, `§2 and below`, `§2.1 → §4`, `Whole spec`.
  Quote highlights work across sections for ranges, best effort as today; section, subtree and
  range comments also mark the covered sections in the gutter. Whole-spec threads list first in
  the threads rail.
- **CLI:** `spec note auth#tokens "…"` (section), `spec note auth#tokens --subtree "…"`,
  `spec note auth#tokens..rollout "…"` (range), `spec note auth "…"` (spec). `--quote` keeps
  working for the quote scope.
- **`spec check <section>`** lists every open note that covers the section: its own notes,
  subtree notes of its ancestors, ranges spanning it, and spec-level notes.
- `spec watch` / `await` lines carry the scope, and the released-comment JSON gains `scope`
  and `span` fields.

<!-- agtrack:id viewer-resolve-in-one-step -->
## 6. Viewer: resolve in one step

- Clicking **Resolve** on a thread or reply resolves it immediately, with no form. The card
  collapses and a toast offers **Undo** for 8 seconds; undo reopens the note.
- **Resolve with note…** stays available as a secondary action (a small menu beside Resolve,
  and `Shift+E`) for when the human wants to say why.
- New endpoint `POST /api/spec/{spec}/note/{id}/reopen` and the same pair under the browse API,
  so undo works in both viewers.
- The same applies wherever the browse viewer (`agtrack serve`) resolves a note or a handoff.
  Deletes keep their confirmation; only resolve loses it.
- Resolving still records who resolved and when; a human's notes are still never resolved by
  the agent (the CLI is unchanged).

<!-- agtrack:id viewer-keyboard-navigation -->
## 7. Viewer: keyboard navigation

Everything the viewer does must be reachable from the keyboard: reading, moving between
sections and threads, selecting text, commenting, replying, resolving, approving, releasing
and downloading. Single-key shortcuts are ignored while typing in a field and while a dialog is
open (dialogs have their own keys).

### Spec viewer keymap

| Key | Action |
|---|---|
| `?` | keyboard help overlay (also lists the palette) |
| `Ctrl/Cmd+K` | command palette (section 8) |
| `/` | filter the outline |
| `j` / `k` | next / previous section (focus ring, scrolled into view) |
| `[` / `]` | previous / next top-level section |
| `Home` / `End` | first / last section |
| `n` / `p` | next / previous open thread (selects it, scrolls its quote into view) |
| `Shift+N` / `Shift+P` | next / previous thread, resolved included |
| `v` | start a keyboard selection in the focused section (see below) |
| `c` | comment: on the selection, else on the focused section |
| `C` | comment on the whole spec |
| `r` | reply to the selected thread |
| `e` / `Shift+E` | resolve the selected thread / resolve with a note |
| `u` | reopen the selected thread |
| `a` | approve dialog |
| `s` | send held comments to the agent (release) |
| `d` | download the markdown |
| `o` / `t` | toggle the outline / the threads rail (drawers on narrow screens) |
| `Esc` | close the topmost dialog, drawer or selection |

### Selecting text without a mouse

`v` starts a selection at the first sentence of the focused section, using the browser's own
Selection API so assistive technology sees it.

- `→` / `←` extend or shrink the end by a word.
- `Shift+→` / `Shift+←` extend or shrink it by a sentence.
- `↓` / `↑` extend or shrink it by a block (paragraph, list item, table row).

Extending past the section's end continues into the next section and turns the comment into a
range. `c` or `Enter` opens the comment dialog on the selection, and `Esc` cancels.

### Dialogs and focus

Dialogs trap focus. `Ctrl/Cmd+Enter` submits, as it does today in the comment dialog, and
`Esc` closes. Focus returns to the element that opened the dialog. The scope chips are a
radio group, navigated with arrow keys.

### Browse viewer (`agtrack serve`)

The browse viewer gets the same help, palette, `Esc` and dialog behaviour.

- `j` / `k` move through list rows and `Enter` opens one.
- `g` followed by a letter jumps: `g p` projects, `g t` tasks, `g s` specs, `g n` notes,
  `g r` rules.

### Rules

- Every shortcut duplicates a visible control; nothing is keyboard-only.
- Focus is always visible.
- The help overlay has a switch that turns single-key shortcuts off, kept in `localStorage`
  (WCAG 2.1.4). Modifier shortcuts and the palette stay on.

<!-- agtrack:id command-palette -->
## 8. Command palette

`Ctrl/Cmd+K` opens a palette in both viewers: a text field over a ranked list. Today the same
keys focus the outline filter, which keeps `/`.

- **What it finds:**
  - commands available right now, e.g. "Resolve thread", "Approve revision", "Download
    markdown", "Comment on whole spec", "Toggle outline", "Show keyboard help";
  - the spec's sections and threads.
- **Browse mode adds** specs, tasks (by `#id` or title), projects, open notes and rules,
  loaded from the existing `/api/browse` endpoints.
- **Under a standalone `spec serve`** the palette covers that spec only.
- **Prefixes:** `>` commands only, `#` sections and threads, `@` tasks and projects. With no
  prefix everything is ranked together.
- **Ranking:** fuzzy matching by subsequence, scored on word starts. Recently used entries are
  boosted, and at most 50 rows are rendered.
- **Each row shows** its kind and its keyboard shortcut, if any, so the palette teaches the
  keys.
- **Choosing an entry** runs the command or navigates: scroll to a section, open a thread,
  open a task's drawer, switch to a project.
- **Accessibility:** the field is a combobox with a listbox (`aria-activedescendant`). `↑`/`↓`
  move, `Enter` runs, `Esc` closes.
- **No new server endpoint.** The palette uses data the page already has or the browse API
  already serves.

<!-- agtrack:id cli-ergonomics-accept-the-forms-agents-guess -->
## 9. CLI ergonomics: accept the forms agents guess

Agents repeatedly guess forms that are usage errors today. Accept the common ones, and make
every usage error point at the right form.

- `describe` accepts multi-word command paths: `agtrack describe task artifact`,
  `agtrack describe "spec add"`.
- `task artifact <id>` accepts `--branch/--commit/--file/--url/--pr/--run/--worktree <value>`
  (repeatable, combinable) as aliases for the positional `<kind> <value>` form. Its usage error
  shows a working example.
- `note add <task> <body>` and `note add -t <task> <body>` are aliases for `task note`.
  `note add <spec>#<section>` maps to `spec note`.
- `task ls --spec <spec>[#section]` lists tasks linked to the spec or section.
- `log add -t` and `task note` accept several task ids. They write one entry per task in one
  transaction, which replaces copying the same note onto six tasks.
- **"Did you mean":** on an unknown command, subcommand or flag, the usage error suggests the
  closest valid path. It uses edit distance over command paths and flags, plus a table of
  known agent guesses with their correct form. Exit code stays 2. Under `-f json` the
  suggestion is in a `hint` field.
- The skill and README in this repo are checked for every command form they show. A test runs
  each fenced `agtrack …` example through the parser (without executing it) and fails on a
  usage error.

<!-- agtrack:id notes-and-handoffs -->
## 10. Notes and handoffs

- **Relayed statements:** `--said-by NAME --quote "exact words"` on `task note`, `log add`,
  `spec note` and `note reply`. It records that a human said something in chat and an agent
  wrote it down. Stored in `notes.said_by` / `notes.quote` (events get `said_by`). It is shown
  as `NAME (relayed by <actor>): "…"`.
- **Relayed approvals:** `spec approve <spec> --said-by NAME --quote "…"` records an approval
  the human gave in chat. It is shown as relayed in the viewer and in `spec status`, never as
  a click. See Q3.
- **A new handoff supersedes older ones:** writing a handoff on a task resolves that actor's
  earlier unresolved handoffs on the same task, with resolution `superseded by note N`.
  Handoffs by other actors are untouched.
- **Self-handoffs are acknowledged on pickup:** when an actor claims or starts a task carrying
  its own unacknowledged handoffs, they are acked automatically ("picked up by the author").
- **Closing a task resolves agent handoffs:** `task done` resolves the task's open handoffs
  written by agents, with resolution `task closed`. Notes written by a human, and blockers and
  questions from anyone, stay open and are listed in the `task done` output.

<!-- agtrack:id output-and-doctor-fixes -->
## 11. Output and doctor fixes

- **`resume` prints a raw Go value** on the `stale` line in plain and table formats:
  `stale &{[age last_event open_steps stale_reason] map[…]}`. Render it as
  `stale     idle 23d (last event 2026-11-16, 0 open steps)`. JSON output is unchanged. Golden
  tests cover the plain and table forms of every `resume` line holding a structured value.
- **`doctor` reports `missing_pr` for work merged without a PR.** No finding is raised when
  either of these holds:
  - the task has `merged:<sha>` evidence, the new evidence kind;
  - its `commit` artifact is an ancestor of a base branch in the task's recorded worktree,
    checked with `git merge-base --is-ancestor` when that path still exists.

  `pr none <task> --reason TEXT` records a deliberate no-PR delivery.
- **`doctor --fix`** applies the suggested command for the fixable kinds, with
  `[--kind K,...] [--by self|ACTOR] [--yes]`:
  - `finished_parent_open` → `task done`;
  - `unacked_handoff` by the same actor → `note ack`;
  - `stale_claim` → release.

  Without `--yes` it prints what it would run. It never resolves a human's note.

<!-- agtrack:id specs-and-branches -->
## 12. Specs and branches

A spec file can differ between branches. Today a task on a branch that carries a newer spec
revision cannot be linked to a section that exists only there, if the head revision was
imported from another branch.

- Each revision records the branch it was imported from (`spec_versions.git_branch`, null for
  stored specs and detached HEADs). `spec status` and the viewer's revision list show it.
- `spec link <spec>#<section> <task> --rev N` links against a section that exists in revision N
  even when the head lacks it. The link records `agreed_version_id = N`, and `spec stale`
  reports it as drift until the head contains the section.
- History stays linear; no per-branch heads.

<!-- agtrack:id security -->
## 13. Security

Profile: a single-user tool on one machine (`app-profile: tenancy=personal risk=low`), stage
S0. The viewer binds 127.0.0.1, authenticates with a 32-byte capability token (query on first
load, then a SameSite=Strict cookie or the token header), checks the Host header against DNS
rebinding, sends a strict CSP and `nosniff`, renders every note body and quote as text, and
caps request bodies at 1 MiB. None of that changes.

New entry points:

- `GET /api/spec/{spec}/markdown`;
- `POST …/note/{id}/reopen`, in both APIs;
- new `scope` / `span` fields on the existing note `POST`.

No new store beyond columns, and no new trust boundary or integration. The palette and keymap
are client-side only.

| Boundary | Threat | Mitigation | Test |
|---|---|---|---|
| browser → markdown export | Information disclosure to another local site | Same token/cookie check as every API route; Host check; `Cache-Control: no-store`; attachment disposition (APP-066 in spirit for a local tool) | `TestMarkdownExportRequiresToken`, `TestMarkdownExportHeaders` |
| browser → markdown export | Header injection via file name | File name built from the slug (`[a-z0-9-]`) and an integer only (APP-167) | `TestMarkdownExportFilename` |
| browser → reopen / note POST | Cross-site request forgery | POST only, `application/json` required (`requireJSON`), token or SameSite=Strict cookie; no state change on GET (APP-078) | `TestReopenRejectsFormPost`, `TestReopenRequiresToken` |
| browser → note POST | Oversized range quote | Body cap 1 MiB as today; quote cap 4 KiB enforced in the store (APP-096) | `TestRangeQuoteCapped` |
| CLI → `spec export -o` / `spec mv` | Overwriting a file | `-o` and `spec mv` to a stored→file path refuse an existing file without `--force`; paths are resolved and reported in full (APP-051) | `TestSpecExportRefusesOverwrite`, `TestSpecMvRefusesOverwrite` |
| CLI → stored spec import | Oversized input | 4 MiB cap per revision (APP-096) | `TestSpecImportSizeCap` |
| viewer rendering | Script injection through scope labels or palette rows | Labels and rows built with `textContent` only (APP-048) | browser check: a heading containing `<img onerror>` renders as text in the palette and on a card |

**Risk tiers.** Every new state change is T1: local, single-user, reversible. Resolve is
undone with reopen, retire with unretire, `spec mv` by moving back, and `doctor --fix` actions
are idempotent status changes. No step-up or hold.

**Abuse and cost.** Not applicable beyond the caps above. One local user, no metered calls.

Security
Rules: APP-048, APP-051, APP-066, APP-078, APP-096, APP-167 · Checklist: S0-P1 · Threats: n/a (local single-user tool; no catalog threat applies beyond the rows above)

<!-- agtrack:id schema-migration-and-rollout -->
## 14. Schema migration and rollout

All changes are additive and arrive as schema **v5** through the existing in-binary migration
path (`internal/db/schema.go`). It takes a `VACUUM INTO <db>.v4.bak` copy first, as earlier
migrations did.

| Table | New column | Default / backfill |
|---|---|---|
| `specs` | `storage` | `'file'` |
| `spec_versions` | `uncommitted`, `git_branch` | `0`, NULL |
| `notes` | `scope`, `span_anchor_id`, `said_by` | backfilled as in section 5; NULL |
| `events` | `said_by` | NULL |

- New evidence kind `merged` and the `pr none` record reuse existing tables (`task_evidence`,
  `artifacts` with kind `no-pr`).
- New config keys: `pin.ttl`, `project.unlinked_repo`, `spec.require_commit`.
- The release notes carry the same warning as the v3→v4 move. The first v5 binary migrates the
  shared database and older binaries then refuse it, so every agent switches together
  (`agtrack skill install` in the same minute).
- The skill (`skills/agtrack`) and README are updated in the same change for every command and
  behaviour above. The spec-review reference loses the "commit only the spec file before
  sync" step as a requirement, keeping it as a recommendation.

<!-- agtrack:id tests -->
## 15. Tests

- Go tests for each CLI and store behaviour named above, in the existing `internal/cli`,
  `internal/store` and `internal/web` test files, plus golden updates.
- The migration test opens a v4 fixture database, migrates it and checks the backfill.
- Browser checks for the viewer use the existing headless-browser harness (`viewer` browser
  checks):
  - keyboard-only walkthrough: open, move to a section, select text with `v`, comment, reply,
    resolve, undo, approve, download, with no pointer events;
  - palette search and run;
  - range and whole-spec comments;
  - one-step resolve with undo.

  Checks run at 1280 and 390 px, light and dark.
- The documentation-forms test from section 9.

<!-- agtrack:id open-questions -->
## 16. Open questions

Each default is what gets built if approval does not say otherwise.

- **Q1. Unlinked repo plus a pin: warn or refuse?** Default: warn on stderr and write to the
  pin; `project.unlinked_repo refuse` opts into refusing. Refusing by default would break
  agents that work in scratch repos on purpose.
- **Q2. Should uncommitted revisions be approvable?** Default: yes, marked uncommitted
  everywhere; `spec.require_commit true` restores the old rule. It follows from "create and
  update without committing".
- **Q3. Relayed approvals from chat: allowed by default?** Default: allowed and always
  labelled "relayed by <agent>". Alternative: off unless `review.relayed_approval true`.
- **Q4. Export with open comments inlined (as blockquotes or footnotes)?** Default: not in this
  batch. The download is the spec as written.
- **Q5. Pin TTL default.** Default: 12 hours since the pin was set or last used.

<!-- agtrack:id build-order -->
## 17. Build order

1. Section 1 (project resolution) and section 11 (output and doctor fixes): they fix silent
   wrong state.
2. Section 14's migration, then sections 2, 3, 4 and 12 (spec storage, export, lifecycle,
   branches).
3. Sections 5 and 6 (comment scope, one-step resolve), then sections 7 and 8 (keyboard,
   palette).
4. Sections 9 and 10 (CLI aliases, notes and handoffs), then documentation and skill updates.

The whole spec is built in one run after approval; the order above is sequencing, not a stop
point.
