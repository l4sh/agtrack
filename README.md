# agtrack

A task tracker built for coding agents and the humans who work with them: contexts,
projects, tasks, subtasks, a worklog, and markdown **specs** that can be addressed by
section, annotated, reviewed in a browser, and linked to the tasks that implement them.
It is one static binary over one SQLite file.

```console
$ agtrack resume
project   work/orbiter:api   repo github.com/acme-tools/orbiter
task      #1 [~] Rotate refresh tokens on use   started 2026-09-26 by codex
claim     codex until 2026-09-29 15:20
steps     1.1    [x] parse the grace window
          1.2    [~] invalidate the old token
          1.3    [ ] backfill existing sessions
notes     > alex: grace window must be configurable, not 60s hardcoded  (note 7)
spec      auth#tokens__rotation  changed since #1 was linked (v3 -> v5)
blocked   none
recent    09-27 14:02 codex 1.1 status todo -> done
```

## Scope: one machine

agtrack is a **per-machine store**. Every agent and every checkout on a machine shares one
database; agents on two machines share nothing. Do not point `AGTRACK_DB` at a network
share: SQLite's WAL mode needs every process on the same host. Every entity carries a
`uid` so a cross-machine transport can be added later without renumbering anything.

## Install

Download a release archive for your platform (`linux/amd64`, `linux/arm64`,
`darwin/amd64`, `darwin/arm64`), check it against `SHA256SUMS`, and put the binary on your
`PATH`:

```sh
version=2.0.0
os=$(uname -s | tr A-Z a-z); arch=$(uname -m); [ "$arch" = x86_64 ] && arch=amd64; [ "$arch" = aarch64 ] && arch=arm64
curl -LO https://github.com/l4sh/agtrack/releases/download/v$version/agtrack_${version}_${os}_${arch}.tar.gz
tar -xzf agtrack_${version}_${os}_${arch}.tar.gz
install -m 0755 agtrack_${version}_${os}_${arch}/agtrack ~/.local/bin/agtrack
```

Or build from source (Go 1.24+, no cgo, no C toolchain):

```sh
go install github.com/l4sh/agtrack/cmd/agtrack@latest
# or, from a checkout, all four targets with checksums:
scripts/build-release.sh 2.0.0
```

### The agent skill

agtrack ships an agent skill (`skills/agtrack/SKILL.md` plus reference files, in the
open SKILL.md format) that teaches coding agents how to use it. The binary embeds the
skill that matches its version:

```sh
agtrack skill install                 # every harness found under $HOME (Claude Code, Codex, Antigravity/Gemini CLI)
agtrack skill install --agent claude  # just one (claude, codex, agy, all)
agtrack skill install --dir .claude/skills   # any skills directory, e.g. a project's
agtrack skill status                  # where it is installed, and whether it is current
agtrack skill uninstall --agent codex
agtrack skill print                   # SKILL.md to stdout, for harnesses without skill folders
```

Installs are copies with a marker file, so `skill status` reports outdated or locally
edited copies, and an existing skill agtrack did not install (for example a symlink) is
only replaced with `--force`. Re-run `agtrack skill install` after upgrading the binary.

Harness skill directories: Claude Code `~/.claude/skills`, Codex `~/.codex/skills`,
Antigravity/Gemini CLI `~/.gemini/config/skills`. For any other harness that reads
SKILL.md skills, use `--dir`. The skill sits in the standard `skills/<name>/SKILL.md` layout, so repository-based
installers such as `npx skills add l4sh/agtrack` should find it (not yet tested).

On macOS an unsigned binary downloaded by a browser is quarantined; `xattr -d
com.apple.quarantine ./agtrack` clears it (archives fetched with `curl` are not affected).

## Storage

The database is resolved from `--db PATH`, else `$AGTRACK_DB`, else
`$XDG_DATA_HOME/agtrack/agtrack.db`, else `~/.local/share/agtrack/agtrack.db`.

**Sandboxed agents need `AGTRACK_DB`.** WAL mode creates `-wal` and `-shm` files beside the
database, so a process needs write access to the *directory*; an agent confined to its
workspace cannot use the default location. The error names the path it tried and exits 5.

**Upgrading from agtrack 1.x (Python).** The Go build opens an existing schema-v2 database
in place and migrates it to v3 on first open: existing ids, including worklog event ids,
are kept. The migration is one-way — the Python build refuses a v3 database — so before
migrating agtrack writes a consistent copy of the old file to `<db>.v2.bak` (restore it with
`mv agtrack.db.v2.bak agtrack.db` to go back to 1.x, losing anything written since).

| Variable | Effect |
|---|---|
| `AGTRACK_DB` | database path |
| `AGTRACK_ACTOR` | who is writing: recorded on every note and worklog entry, and scopes the project pin to this actor (`--actor` overrides) |
| `AGTRACK_FORMAT` | default output format |
| `NO_COLOR` | disables colour (so do `--no-color` and any non-terminal stdout) |

## For agents: start here

```sh
agtrack grammar          # one screen: refs, statuses, formats, exit codes, the core commands
agtrack resume           # where am I: task, steps, open notes, spec drift, blockers, claims, recent log
```

The commands an agent actually uses:

```sh
agtrack next --claim                                  # take the next doable task (skips claimed and blocked)
agtrack task add "title" -p . --step one --step two --idem "$KEY"
agtrack sub start 12.1; agtrack sub done 12.1          # a step pulls a todo task into in-progress
agtrack task note 12 --kind handoff "what the next agent needs"
agtrack log add -t 12 "milestone or blocker, and why"
agtrack task checkpoint 12 --next "next action" --file state.md   # versioned working state; resume shows it
agtrack task done 12                                    # releases the claim
```

- **Closure and hygiene**: `sub done 12.3 --close-parent` closes the task with its last
  step (otherwise a hint says so); `sub next 12` closes the current step and starts the
  next; `--evidence commit:SHA` on `task done`/`sub done`; `next` flags stale tasks with `!`
  (`next --stale`, `task done-check [--apply --yes]`, `config set next.stale_days N`);
  `task snooze 97 --until 3d` / `task unsnooze` / `next --parked`. Mutations may return a
  `hint` (JSON) or a final `→ command` line.
- **Batch**: `agtrack batch [--file ops.jsonl] [--continue]` runs JSON-line ops
  (`{"argv":[...]}` or `{"op":"sub done","args":{...}}`) in one transaction, one result line
  per op; the first failure rolls everything back unless `--continue`.
- **Resume is stable and incremental.** `resume -f json` always carries the same top-level
  keys (`agtrack describe resume` lists them) and a `cursor`; `resume --since <cursor>`
  returns only what changed; `resume --section checkpoint,handoffs` returns just those
  sections, uncapped. `resume` prints `MISMATCH:` when the cwd's branch or worktree is not the
  task's; `task verify-context 12` exits 4 on the same check.
- **Sessions.** Writes carry a session id (`AGTRACK_SESSION`, else `CLAUDE_CODE_SESSION_ID`,
  `CODEX_SESSION_ID` / `CODEX_THREAD_ID`; `--session` overrides). `resume` and `next` prefer
  this actor's claim from this session; `watch --session-not self` ignores your own session.

- **The repo you stand in wins.** A command given no `-p` uses the project linked to the
  cwd's git remote; only outside a linked repo does it fall back to a pin. `project use`
  pins for the current `AGTRACK_ACTOR` and session, together with its context (`--sticky`:
  every session of that actor; the human, with no actor, keeps one global pin); `ctx use`
  pins a context for the session too. `next` lists the resolved project. Agent pins expire after
  `config pin.ttl` (default `12h`, `0` never). A pin that disagrees with the repo, an expired
  pin and a pinned write from a repo no project links (`config project.unlinked_repo
  warn|refuse`) each print one line on stderr, and a create that fell back to an agent pin
  says where it filed. `resume` and `info` report `project_source`. `ctx use` drops a
  project pin that lies in another context; an unqualified write with no resolvable
  project fails instead of guessing. `-p .` resolves the project linked to the cwd's git
  remote.
- **Moving things.** `task set 12 --move home/infra` moves a task to any project, in any
  context. `project set work/app --move home` re-homes a project, with its subprojects, tasks,
  specs, repo links, rules and lessons; `--move home/infra` makes it a subproject of `infra`
  instead (projects nest one level, so a project that has subprojects cannot become one).
  Pins on a moved project follow it. `project merge platform:tools --into platform` folds
  one project into another instead — tasks, specs, repo links, notes, worklog, rules,
  lessons and pins — and deletes the emptied source; it previews until you add `--yes`.
- **Retries are safe** with `--idem KEY` on any create: a retry with the same key reprints
  the first result and writes nothing; the same key with a different request is refused
  (`request_key_reused`).
- **Claims are advisory and expire** (`task claim 12 --ttl 45m`, `--steal`, `task release`,
  `task ls --unclaimed`). A live claim held by the same actor in another session is taken
  over only with `--steal`. They never block a write; they tell `resume`, `next` and `task ls`
  who is on what. A claim cannot fence a git worktree: an expired holder may still be editing.
  `claims [--stale 15m]` shows holders and who went quiet; `task transfer 12 --to X` hands a
  task over with a handoff note; `watch --until stale` exits 14 when a claim goes quiet.
- **Diagnostics**: `doctor [-p REF] [--strict]` is a read-only health check (stale tasks and
  claims, unacked handoffs, actor drift, done tasks with a branch and no PR, stale lessons,
  proposed rules); every finding carries a `suggested` command, `--strict` exits 4 on findings.
  `doctor --fix [--kind K,...] [--by self|ACTOR]` lists the suggested commands of the fixable
  findings (`finished_parent_open`, your own `unacked_handoff`, `stale_claim`) and `--yes`
  runs them; it never resolves a note. A task delivered without a PR on purpose is not
  reported as `missing_pr` when it has `merged:SHA` evidence, a `pr none 12 --reason TEXT`
  record, or a commit artifact already on a base branch of its recorded worktree.
  `info --usage [--since 30d]` counts events per actor and per command family, and events with
  no actor.
- **Acknowledge handoffs**: `note ack 7` takes on a handoff, blocker or question (resolving
  stays separate); `notes --unacked` lists the ones nobody took. `task note 12 --kind
  handoff --close 12.3 "..."` hands off and finishes the step in one transaction. A new
  handoff resolves the same actor's earlier unresolved handoffs on the task (`superseded by
  note N`); claiming or starting a task in a later session acks the actor's own handoffs;
  `task done` resolves the task's handoffs written by agents (`task closed`) and names on
  stderr the notes it leaves open (a human's handoffs, blockers, questions).
- **Relayed statements**: `--said-by NAME --quote "exact words"` on `task note`, `log add`
  and `note reply` records what a human said in chat; it shows as `NAME (relayed by
  ACTOR): "…"` and is stored as `said_by`/`said_quote` on the note and `said_by` on the event.
- **Several tasks at once**: `task note 12,13,14 "…"` and `log add -t 12 -t 13 "…"` (or
  `-t 12,13`) write one entry per task in one transaction.
- **Dependencies** (`task block 14 --on 12`) keep blocked tasks out of `next`; `task ls
  --ready` lists the doable ones. Blocked-ness is not a status.
- **Typed notes**: `--kind note|decision|handoff|blocker|question`. Only handoffs, blockers
  and questions wait for someone, so only they are open; a `note` or `decision` is a record
  (list them with `notes --kind note`). `notes -p .` lists every open one; `note resolve 7 --note why`, `note reopen`, `note reply`, `note rm`.
- **Actors**: optional registry (`actor add <slug> [--kind agent|human] [--alias A]`, `actor alias`,
  `actor ls`, `actor rm`, `actor merge <alias> --into <slug> --yes`). Writes store the canonical
  slug; an unregistered actor warns (`config set actor.strict true` makes it fail), and
  `config set actor.required true` fails writes with no actor. `config set rules.approvers a,b`
  (default `human`) names who may approve rules. Settings: `config get` lists them.
- **Artifacts**: `task artifact 12 branch feat/x`, `... file auth/tokens.py --label "..."`, or
  the flag form `task artifact 12 --branch feat/x --commit abc123 --pr URL` (repeatable).
  `task ls --spec auth[#section]` lists the tasks linked to a spec or a section.
  Inside a git checkout, `task start`, `task claim`, `sub start` (when it pulls the task into
  progress) and `next --claim` record the `branch` and `worktree` artifacts if the task has none
  for this checkout, and warn when the branch is a base branch (`main`, `master`, `develop`,
  `dev`, `stage`, `staging`, `trunk`, and the repo's `origin/HEAD`). `task done` records HEAD as a
  `commit` artifact and as `commit:` evidence. `--no-git` turns it off per call, `config set
  git.auto false` everywhere. git failures only warn. `task ls --missing-artifact branch|pr`.
- **PR state**: `pr sync [-p REF]` runs `gh pr view <url> --json state,mergedAt` for each linked
  PR (read only, never writes to GitHub), updates the stored state, and lists open tasks whose PR
  merged with their `task done` command. PRs it cannot read are skipped with the reason.

- **Standing rules**: `rule add deny|allow|require|remember ... [-g|-c CTX|-p REF|-t ID]
  --quote "the human's words"` (an agent's `allow` and `--hard` rules are proposed until
  `rule approve`), `rule propose`, `rule revoke 3 --note why`, `rule show`, `rules -p .`
  (effective set, narrowest first; `--proposed`, `--all`). Verbs: commit, push, pr, merge,
  release, write, install, migrate, delete, deploy, external-post, config; checks:
  branch-not-base, browser-check, tests-pass, ask-first. Conditions: `--path GLOB`, `--repo`,
  `--where branch=GLOB|base=true`; expiry: `--until 3d`, `--until-task-closed`,
  `--for-session`.
- **`check <verb>`** resolves the rules for the cwd (task → project → parent → context →
  global) and exits 0 allow, 20 deny, 21 hard deny, 22 needs approval, with
  `{"action","decision","hard","matched","allowed_by","hint"}` under `-f json`. A deny
  accumulates; an approved allow at the same or a narrower scope cancels an `--overridable`
  non-hard deny; `require branch-not-base` fails on main/master/develop/dev/stage/staging/trunk
  and the repo's origin/HEAD. Fast enough for a pre-tool hook (a benchmark guards it).
- **Lessons**: `lesson add "title" [--body|--body-file] [--kind gotcha|fix|decision|fact]
  [--path GLOB] [--cmd PREFIX] [--topic T]`, `lessons [--path FILE] [--cmd CMD] [--topic T]
  [--q TEXT] [--unverified 30d] [-x]`, `lesson show|verify|retire|amend`. Lessons not verified
  for 90 days (`config set lessons.stale_days N`) read as `unverified since ...`. Adding a rule
  or lesson similar to one at the same or a wider scope is refused (`--supersedes N` or
  `--force`).

### Installing the hooks by hand

`agtrack hooks print claude|codex [--event session-start|session-end|pre-commit]` prints
configuration and scripts; it installs nothing, because hooks live in user-level configuration.

1. `agtrack hooks print claude` (or `codex`). Each event prints a JSON block and, for
   `session-end` and `pre-commit`, a shell script with its target path.
2. Save each script at the printed path (`~/.claude/hooks/agtrack-*.sh`, or `~/.codex/hooks/`)
   and `chmod +x` it.
3. Merge the JSON into `~/.claude/settings.json` (Codex: `~/.codex/hooks.json`, with
   `hooks = true` under `[features]` in `~/.codex/config.toml`). If the file already has a
   `SessionStart`, `Stop` or `PreToolUse` array, append the printed entry to it.
4. Restart the harness. `session-start` runs `agtrack resume`; `session-end` blocks the stop once
   to list `task done-check` candidates and unacknowledged handoffs; `pre-commit` runs `agtrack
   check <verb>` before `git commit|push` and `gh pr|release` (exit 20/21 deny, 22 needs approval,
   anything else lets the command through).

The Codex output was checked against a local install for the file location and `SessionStart`;
`Stop` and `PreToolUse` use the same schema but were not run.

## References

| Kind | Syntax |
|---|---|
| context | `personal`, `company-a` |
| project | `orbiter`, `orbiter:frontend`, `work/orbiter:frontend`, `.` for the cwd repo |
| task | `12`, `#12` |
| subtask | `47` (id) or `12.3` (task 12, third step) |
| status | `todo`, `in-progress`, `done`, `cancelled` plus aliases (`wip`, `doing`, `complete`, ...); filters also take `open`, `closed`, `all` and comma lists |
| spec | `auth`, `orbiter:api/auth` |
| section | `auth#tokens__rotation` (path slug from the heading hierarchy), `auth#grace-policy` (a pin), `auth@3#tokens__rotation` (a past revision) |

## Specs

A spec is a markdown file in the repo. The file owns the prose; agtrack owns sections,
annotations and task links. Pins flow the other way only when something durable needs one.

```sh
agtrack spec add specs/auth.md -p .          # v1; the file is not modified
agtrack spec toc auth                         # sections, notes, linked tasks
agtrack spec show auth#tokens__rotation       # the section body, nothing else
agtrack spec find auth "grace window"         # FTS5 search over head revisions
agtrack spec note auth#tokens__rotation --kind question --quote "grace window of 60s" "per client?"
agtrack spec link auth#tokens__rotation 12    # stamps what the task agreed to
agtrack spec sync auth                        # import an edited file as a new revision
agtrack spec stale auth                       # tasks whose sections changed under them
```

Sections are addressed by a **path slug** derived from the heading hierarchy
(`## Tokens` → `### Rotation` is `tokens__rotation`), so the document needs no markup. A
slug does not survive a heading rename, so the first note or link on a section **pins** it
by inserting one line above its heading — `<!-- agtrack:id grace-policy -->` — and says so.
Nothing else is ever written to the file. A table or block can be anchored by hand with
`<!-- agtrack:block lifetimes -->`.

`spec sync` reconciles a new revision deterministically: pins first, then identical path,
then identical heading elsewhere (moved), then body similarity (renamed, with a
confidence), else new. A pinned section that disappears is **orphaned, never deleted**, and
keeps its notes and links; splits and merges are never guessed (`spec relink`).

**No commit needed.** `spec add` and `spec sync` import the file as it is on disk. A
revision whose file differs from HEAD is marked **uncommitted** (`v7 (uncommitted)` in `spec
status`, `toc` and the viewer); commit and blob are recorded only for a clean file. An
uncommitted revision can be approved, and the approval says so. `config set
spec.require_commit true` restores the old rule: `add`, `sync` and `approve` of an
uncommitted revision fail with exit 4. Each revision records the branch it came from.

**Stored specs** live only in the store, with no file:

```sh
agtrack spec add --stored auth -p acme/shop --title "Auth" --from draft.md   # or --from - (stdin)
agtrack spec sync auth --from draft.md                                       # the next revision
agtrack spec export auth -o docs/auth.md                                     # write it out
agtrack spec mv auth docs/auth.md                                            # make it a file spec
```

Their pins live in the store and are written into exports, so an exported file round-trips
through `spec add`. Every revision is capped at 4 MiB.

**Export and lifecycle:**

- `spec export SPEC [--rev N] [-o FILE] [--no-pins] [--force]`: the revision byte for byte
  (stdout by default; `-o` refuses an existing file without `--force`).
- `spec mv SPEC [PATH] [--repo-root DIR] [-p PROJECT] [--slug NEW] [--stored]` relocates a
  spec and keeps its revisions, notes, approvals and task links. It imports the file at the
  new path if its content differs, and `--stored` detaches it from its file.
- `spec relocate --from-root OLD --to-root NEW` follows a renamed checkout for every spec
  under it.
- `spec retire SPEC [--superseded-by SPEC] [--note TEXT]` hides a spec from `spec ls` (`--all`
  shows it). Writes to a retired spec fail with exit 4 naming the successor;
  `spec unretire` reverses it.
- `doctor` reports `spec_missing_file`.
- `spec link SPEC@N#section TASK` (or `--rev N`) links a section that exists only in an
  older revision, for example one from another branch. `spec stale` reports the link until
  the head carries the section.

### Reviewing a spec in the browser

```sh
agtrack spec serve auth            # prints http://127.0.0.1:<port>/s/auth?t=<token>
```

Select text to comment on it; resolve threads; **Send to agent** releases the accumulated
comments (the default `manual` mode — `agtrack config set review.release auto` releases each
comment immediately); **Approve / Ready to build** records an approval for the current
revision plus optional build notes.

**Comment scopes.** A comment quotes text in one section (`quote`), or covers a whole
section (`section`), a section and everything under it (`subtree`), a selection across
sections (`range`) or the whole spec (`spec`). The comment dialog preselects the scope that
matches how it was opened, and you can widen it. From the CLI:

```sh
agtrack spec note auth#tokens "…"                  # section
agtrack spec note auth#tokens --subtree "…"        # section and below
agtrack spec note auth#tokens..sessions "…"        # range
agtrack spec note auth "…"                         # whole spec
```

`spec check SECTION` lists every open note covering the section (its own, subtree notes on
its ancestors, ranges across it, whole-spec notes).

**Resolve** acts in one click, with an Undo toast for 8 seconds (Undo is `note reopen
--thread`: the note and exactly the replies its resolve closed); **with note…** (or
`Shift+E`) asks for a rationale first. **Download .md** (`d`) saves the revision on screen.
An approval relayed from chat (`spec approve auth --said-by NAME --quote "…"`) shows as
relayed.

**Keyboard.** Everything works without a pointer. `?` lists the keys, and its switch turns
single-key shortcuts off (modifier keys and the palette stay on).

| Key | Action |
|---|---|
| `Ctrl/Cmd+K` | command palette: commands (`>`), sections and threads (`#`), tasks and projects (`@`) |
| `/` | filter the outline |
| `j` / `k` | next / previous section |
| `[` / `]` | previous / next top-level section |
| `Home` / `End` | first / last section |
| `n` / `p` | next / previous open thread |
| `Shift+N` / `Shift+P` | next / previous thread, resolved included |
| `v` | start a selection: `→`/`←` by word, `Shift+→`/`Shift+←` by sentence, `↓`/`↑` by block |
| `c` | comment on the selection, or on the focused section |
| `Shift+C` | comment on the whole spec |
| `r` | reply to the selected thread |
| `e` / `Shift+E` | resolve the selected thread / resolve it with a note |
| `u` | reopen the selected thread |
| `a` | approve |
| `s` | send held comments |
| `d` | download the markdown |
| `o` / `t` | toggle the outline / the threads |
| `Esc` | close the topmost dialog, drawer or selection |

`agtrack serve` has the same palette, help and `Esc`. `j`/`k` move through rows and `Enter`
opens one. `g p`, `g t`, `g s`, `g n` and `g r` jump to projects, tasks, specs, open notes
and rules, and `#123` in the palette opens task 123.

The viewer binds `127.0.0.1` only, requires the capability token in the link, validates the
`Host` header, sends no CORS headers, renders markdown without raw HTML and Mermaid at
`securityLevel: 'strict'` from an embedded, pinned copy, and exits after 30 idle minutes.
Every browser action goes through the same store, transactions and attribution as the CLI.

### Browsing and editing everything: `agtrack serve`

```sh
agtrack serve                      # prints http://127.0.0.1:7787/?t=<token>
agtrack serve -c work --as alex --idle 0 --open
agtrack serve --restart            # replace the running server (e.g. after rebuilding)
agtrack serve --rotate-token       # new token: every saved link stops working
```

The address stays the same across restarts: the server listens on `config serve.port`
(default 7787; `0` picks a random port, `--port` overrides it) and reuses the token saved in
`<db>.serve.token` (mode 0600). Open the printed link once, then bookmark it or pick it from
the browser's history. The token stays in the address bar; there is no cookie, which browsers
would also send to other services on 127.0.0.1. Anyone who can read that link can use the
app, so treat it like a password, and rotate it if it leaks (in a screen share, say).
A server started beside the recorded one (`--new`, or another `--as`) gets a one-off token
and a random port. When an open page loses its connection, it sends the token again only to
a server that proves it holds it (a stopped viewer's port may meanwhile belong to another
program), and reconnects by itself once `agtrack serve` is back.

One server per database: a second `agtrack serve` (same `--as`) prints the running
server's link instead of starting another, and `agtrack spec serve <spec>` links to the spec
on it. The running server is recorded in `<db>.serve.json`, which is checked (process alive
and answering with its token) before use and deleted when stale. `--new` opts out.

A local web app over the whole store: contexts, the project tree, tasks with their steps,
dependencies, claims, notes, artifacts and PRs, open notes across a scope, and the worklog.
Every spec opens in the spec viewer above, with the full review flow. From the browser a
human can create tasks, retitle and tag them, change task and step status, release a claim
(after a confirm), add and remove dependencies, add steps, write notes of any kind, reply,
resolve and reopen them, and add worklog entries. There are no deletes, and claims are never
taken from the browser.

Edits run the CLI's own verbs, so they are ordinary events attributed to `--as` (default
`human`, which must differ from the serving actor). An agent sees them with
`agtrack watch -p <project> --actor-not self`, and in `resume` the next time it starts;
spec comments reach `spec watch|await` exactly as under `spec serve`. Agents never need the
URL. The same security rules as `spec serve` apply; the idle timeout defaults to 2h
(`--idle 0` = never).

### Waiting for a human (or another agent)

| Harness | Use |
|---|---|
| Background notifications (Claude Code) | `agtrack spec watch auth --timeout 2h` in the background: one line per comment/approval, a `TERMINAL` line at the end. For agent-to-agent signalling: `agtrack watch -p . --actor-not self --timeout 1h` |
| Background tasks, one notification wanted | `agtrack spec await auth --until approval --timeout 2h` in the background |
| No background tasks (e.g. one-shot `codex exec`) | `agtrack spec await ...` in the foreground; the turn ends waiting |
| Nothing waiting | the comments and the approval are rows in the database; `agtrack resume` shows them on the next action |

Background notification is a harness capability, not a guarantee. The database row is the
signal; the watch is only a latency optimisation. Wait exit codes: 0 approved, 10 comments,
11 timeout, 12 spec changed during the wait, 13 channel lost.

## Output

`-f table` (default), `plain`, `tsv`, `json`, `jsonl` (one object per line), `yaml`.
`--fields a,b` picks columns (and keys of a `show`), `-x` widens, `-q` prints identifiers
only, `--count` prints the number of matches before `--limit`, `--max-bytes N` bounds output
and lists anything it left out with the command that retrieves it.

Structured output is lean: display duplicates (`created`, `mark`, `path`, ...) are left out
of `json`/`yaml`/`jsonl`, and a task's event history appears only with `-x`. Every command,
including mutations and failures, honours the format; under `json`/`yaml`/`jsonl` an error
is one object on **stderr**:

```console
$ agtrack -f json task show 999
{"error":"not_found","code":3,"message":"no such task: 999","entity":"task","ref":"999"}
```

Warnings that are not errors (a pin ignored or expired, where a create was filed) go to
stderr as one `{"notice": "…"}` object per line under `-f json|jsonl|yaml`.

A usage error (exit 2) ends with a suggestion when one is close: `agtrack: hint: did you
mean `+"`agtrack task note`"+`?` (a `"hint"` key under `-f json`). Some forms agents often guess
are accepted as aliases: `note add 12 "…"` and `note add -t 12 "…"` are `task note`
(`note add auth#tokens "…"` is `spec note`), `describe "spec add"` is `describe spec add`.
Every `agtrack …` command shown in this README and in the skill is parsed by a test.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success (also when stdout is closed early, as in `agtrack log \| head`) |
| 1 | error |
| 2 | usage error |
| 3 | not found |
| 4 | conflict (includes a live claim held by someone else, a reused `--idem` key) |
| 5 | database unreachable or broken |
| 10 / 11 / 12 / 13 | `spec await`/`watch`: comments / timeout / spec changed / channel lost |
| 14 | `watch --until stale`: a watched claim went quiet |
| 20 / 21 / 22 | `check`: deny / hard deny / needs approval |
| 130 | interrupted |

## Changes from agtrack 1.x

agtrack 2 is a rewrite of the Python 1.0 build in Go. Its acceptance test is a golden
corpus captured from the Python build (`testdata/golden/`); every intended difference is
recorded against a defect number in `testdata/golden/deltas.json`.

Fixed:

- `ctx use` no longer leaves the project pin pointing into another context, which let an
  unqualified `task add` land in the wrong context with exit 0. Pins are per actor.
- `--count` is the number of matches, not the page size.
- Errors, mutations and every overview honour `-f json`/`yaml`; errors are structured.
- Structured output drops derived duplicates; `task show -f json` no longer embeds the
  event history unless `-x`.
- Every mutation writes its row and its worklog event in one transaction; a multi-part
  command (`task add --step ...`) is all or nothing.
- A repeated status transition is a no-op, including its `--note`.
- Notes can be resolved, reopened, replied to and removed.
- Repository links keep their host (`github.com/x/y` and `gitlab.com/x/y` no longer collide).
- `dump` is documented as a human-readable export; it is not a backup format — copy the
  database file (and its `-wal`) instead.

Deliberately different, not bugs:

- `--help` text is laid out differently (per-verb help no longer repeats the global flags).
- `yaml` output is emitted by a port of the old emitter but is not guaranteed byte-identical.
- Long flags still accept unique prefixes (`--proj` for `--project`), as argparse did.

## Development

```sh
go test ./...                                   # unit, contract and golden tests
go test ./internal/golden -update               # accept Go output for steps listed in deltas.json
python3 scripts/golden/capture.py               # recapture the corpus from the Python 1.0 build
go test -tags devui -run TestDevServer -timeout 0 ./internal/web   # the viewer against fixtures
```

Tests always use temporary databases. `AGTRACK_NOW=2026-09-01T12:00:00Z` freezes agtrack's
clock; it exists for the golden corpus and tests. It changes every timestamp agtrack
writes and moves the "refuse future `--at`" guard with it, so never set it in normal use —
to record past work, use `--at`/`--created`/`--started`/`--closed`. Layout: `cmd/agtrack` (entry), `internal/cli` (command
tree, handlers), `internal/cli/argp` (argparse-compatible parser), `internal/store` (every
read and write), `internal/db` (connection, schema, migrations), `internal/refs` (reference
grammar, time), `internal/render` (output formats), `internal/spec` (markdown sections,
pins, reconciliation), `internal/web` (viewer). The viewer's HTTP contract is
`docs/viewer-api.md`.
