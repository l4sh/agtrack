agtrack 2.2 — schema v5

- **Upgrade all agents at once.** The first binary of this release that opens the shared
  database migrates it to schema v5, and from then on older binaries refuse it ("schema
  version 5 is newer than this agtrack"). Replace the `agtrack` on `PATH` and run `agtrack
  skill install` in the same minute. The migration writes `<db>.v4.bak` first; that copy is
  the way back.
- **Project resolution:** the cwd repo's project wins over any pin. Pins are per session
  (`project use --sticky` for every session of the actor) and agent pins expire (`config
  pin.ttl`, default 12h). A disagreeing or expired pin, a pinned write from an unlinked repo
  (`config project.unlinked_repo warn|refuse`), and a create that fell back to a pin each say
  so on stderr. `resume` and `info` report `project_source`.
- **Specs without a commit:** `spec add`/`sync` import the working copy, and the revision is
  marked uncommitted (`config spec.require_commit true` restores the old rule). New: stored
  specs (`spec add --stored`, `spec sync --from`), `spec export`, `spec mv`, `spec relocate`,
  `spec retire`/`unretire`, branch-tagged revisions, `spec link SPEC@N#section`, and doctor's
  `spec_missing_file`.
- **Review viewer:**
  - comments scoped to a section, a subtree, a range across sections or the whole spec (also
    `spec note`);
  - one-click resolve with Undo;
  - Download .md;
  - full keyboard navigation and a command palette (`Ctrl/Cmd+K`) in both viewers;
  - new `POST /api/spec/{spec}/note/{id}/reopen` and `GET /api/spec/{spec}/markdown`.
- **Notes:** `--said-by NAME --quote "…"` relays what a human said in chat; `spec approve
  --said-by` records a relayed approval. A new handoff supersedes the same actor's earlier
  ones; picking a task up in a later session acks your own handoffs; `task done` resolves
  agent handoffs. `task note 12,13` and `log add -t 12 -t 13` write to several tasks.
- **CLI:** `note add` (alias of `task note`/`spec note`), `task artifact --branch/--commit/…/--pr`,
  `task ls --spec`, `describe "spec add"`, and a did-you-mean hint on usage errors.
- **Sessions:** a session's context pin is its own, like its project pin; `next` follows the
  resolved project; a live claim by the same actor in another session needs `--steal`.
- **Review fixes:**
  - approvals: the viewer approves the revision it showed, front-matter changes make an
    approval stale, and a relayed approval is always recorded;
  - `batch`: `doctor --fix` and pin write-backs stay in its database and transaction;
  - Undo (`note reopen --thread`) reopens exactly the replies a resolve closed;
  - deleting a project removes its specs' comments (v5 also cleans up older leftovers);
  - an idempotency receipt is forgotten when its target is deleted;
  - spec files are never written outside their checkout or through a symlink;
  - concurrent first opens back up race-free.
- **Viewer address:** `agtrack serve` listens on a fixed port (`config serve.port`, default
  7787) and keeps its token in `<db>.serve.token`, so its link survives restarts and can be
  bookmarked; `--rotate-token` replaces it. The token stays in the address bar in both viewers
  and the session cookie is gone: browsers sent it to every service on 127.0.0.1. The bare
  address answers with a page saying to open the full link. An open page that loses its connection
  checks that the server holds its token (an HMAC challenge on `/api/ping`) before sending it
  again, and so does `agtrack serve` before reusing or stopping a recorded server.
- **Fixes:** `resume` printed its stale line as a raw Go value. `doctor` no longer reports
  `missing_pr` for work merged without a PR (`merged:` evidence, `pr none`, or a commit on a
  base branch). `doctor --fix` applies the fixable findings.

agtrack 2.0 — the Go rewrite of agtrack 1.0 (Python).

- One static binary for linux and macOS (amd64, arm64); no runtime to install.
- Opens a 1.x database in place and migrates it to schema v4 (one-way). Before migrating
  it writes a `VACUUM INTO` copy next to the database (`<db>.v2.bak` or `<db>.v3.bak`).
- **Upgrading from an earlier 2.0.0-dev build (schema v3): switch every agent at once.** The
  first v4 binary that opens the shared database migrates it, and from then on older builds
  refuse it ("schema version 4 is newer than this agtrack"). Replace the `agtrack` on `PATH`
  and run `agtrack skill install` in the same minute; the `.v3.bak` copy is the way back.
- New: `resume`, claims, task dependencies, typed and resolvable notes, idempotent creates
  (`--idem`), `-f jsonl`, `--max-bytes`, structured errors, `grammar`/`describe`, `watch`,
  and the `spec` entity with a local browser review loop (`spec serve`, `spec watch`,
  `spec await`).
- Agents: sessions on every write, claim liveness (`claims`, `watch --until stale`),
  checkpoints, delta/sectioned/stable `resume`, `sub done --close-parent`, `sub next`, stale
  tasks in `next`, `task done-check`, evidence on done, `task snooze`, `note ack`,
  `task transfer`, an actor registry, `batch`, automatic branch/commit artifacts, `pr sync`,
  `hooks print`, `doctor`, `info --usage`, `project set --move` (across contexts, with
  subprojects), `project merge`, standing rules with `check` (exit 20/21/22) and
  shared lessons.
- `agtrack serve`: the whole store in a browser — browse and edit tasks, steps and notes,
  approve rules, verify lessons — with one server per database, reused by `spec serve`.
- Fixed: the stale project pin that could misfile a task into another context, `--count`
  with `--limit`, non-atomic mutations, format-blind errors and overviews, and more — see
  "Changes from agtrack 1.x" in the README.
- Deliberately different: `--help` layout, and `yaml` output is not guaranteed
  byte-identical to 1.x.
