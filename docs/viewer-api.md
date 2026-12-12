# Spec viewer and browse app — HTTP contract

The contract between `internal/web` (server) and `internal/web/assets` (the embedded pages).
Security rules are not optional; see the checklist at the end.

One server, two modes:

- **spec** — `agtrack spec serve <spec>`: bound to one spec. Every `/api/spec/{spec}` and
  `/api/events?spec=` call must name it (anything else is `404`). There is no `/` page and no
  `/api/browse/`.
- **browse** — `agtrack serve`: the browse app at `/`, any spec at `/s/{spec}` (resolved per
  request through the CLI's resolver), the browse API under `/api/browse/`, and an event
  stream of every event. See [agtrack serve](#agtrack-serve-browse-mode) below.

## Session

`agtrack spec serve <spec>` binds `127.0.0.1:<port>` (port 0 by default = random), mints a
32-byte `crypto/rand` token (base64url), and prints the URL:

```
http://127.0.0.1:<port>/s/<spec>?t=<token>
```

- Page and SSE requests carry the token as `?t=<token>`.
- API requests carry it in the `X-Agtrack-Token` header, read from the page's own URL.
- The token stays in the address bar: a reload, a bookmark or the browser's history open the
  page again. There is no cookie (browsers would send it to every service on 127.0.0.1,
  whatever the port), and one is never accepted.
- A page request without the token (the bare address typed by hand) gets `403` with a short
  HTML page saying to open the full link.
- `GET /api/ping` with `X-Agtrack-Challenge: <16-128 chars>` needs no token and answers
  `{"proof": base64url(HMAC-SHA256(token, challenge)), "pid": N}`: a client checks that the
  server on the port holds its token before sending it. The pages do this after the event
  stream drops and send nothing until it passes (a stopped viewer's port may be taken by
  another service); `agtrack serve` does it before reusing, stopping or rotating a server.
- Fonts (Inter, JetBrains Mono; latin subset) are vendored under `/assets/vendor/fonts/`
  with their OFL licences and a `VERSIONS` file of sources and sha256 sums — no external font
  requests (`font-src 'self'`).
- `style-src` allows inline styles only because Mermaid's SVG output embeds a `<style>`
  block; scripts stay `'self'` only.
- Every request: `Host` must be `127.0.0.1:<port>` or `localhost:<port>`, else 403.
- Every mutating request: `Content-Type: application/json`, else 415.
- The server exits after an idle timeout (default 30m for `spec serve`, 2h for `agtrack serve`,
  where `--idle 0` disables it). An open event stream alone does not count as activity.

`<spec>` in URLs is the spec ref as typed on the CLI (`auth`, or `orbiter:api/auth`,
URL-escaped).

## GET /s/{spec}?t=TOKEN

The single-page app (`index.html`), plus static assets under `/assets/…` (no token needed for
static assets; they contain no data). CSP header:

```
default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:;
connect-src 'self'; font-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'
```

## GET /api/spec/{spec}

```json
{
  "spec": {
    "slug": "auth", "ref": "orbiter:api/auth", "title": "Authentication v2",
    "source_path": "specs/auth.md", "status": "active",
    "revision": 6, "sha": "7f0d…",
    "release_mode": "manual",
    "approval": {"id": 50, "by": "alex", "at": "2026-09-29T14:08:11Z",
                 "revision": 6, "note": "ship it"} ,
    "approval_stale": false,
    "pending_comments": 2,
    "storage": "file", "superseded_by": null, "retired": null,
    "uncommitted": false, "git_branch": "main",
    "revisions": [{"n": 6, "imported_at": "…", "actor": "codex",
                   "git_branch": "main", "uncommitted": false}]
  },
  "front_matter": {"title": "Authentication v2", "owner": "alex"},
  "sections": [
    {"ordinal": 0, "slug": "root", "pin": null, "number": "", "heading": "",
     "level": 0, "kind": "root", "path": "",
     "html": "<p>…</p>", "has_mermaid": false,
     "line_start": 7, "line_end": 9,
     "open_notes": 0, "tasks": []},
    {"ordinal": 3, "slug": "tokens__rotation", "pin": "grace-policy", "number": "2.1",
     "heading": "Rotation", "level": 3, "kind": "heading", "path": "Tokens / Rotation",
     "html": "…", "has_mermaid": false, "line_start": 27, "line_end": 45,
     "open_notes": 1, "tasks": [12, 13]}
  ],
  "notes": [
    {"id": 41, "section": "tokens__rotation", "anchor": "grace-policy",
     "kind": "question", "body": "is 60s per-client?", "actor": "alex",
     "created_at": "2026-09-29T14:01:00Z", "quote": "grace window of 60s",
     "quote_ok": true, "parent_id": null, "resolved_at": null, "resolved_by": null,
     "released": false}
  ],
  "build_notes": [{"id": 44, "body": "don't touch billing", "actor": "alex",
                   "created_at": "…"}],
  "viewer": {"actor": "alex"},
  "cursor": 2074
}
```

- `viewer.actor` is the name browser actions are attributed to (`spec serve --as`, default
  `human`). The page uses it to tell the reviewer's own notes from other actors' (agents).

- `html` is server-rendered by goldmark **without** `html.WithUnsafe()` and sanitised; raw HTML
  in the spec is escaped. The heading itself is not part of `html` — the page renders it
  from `heading`/`level`/`number`.
- Mermaid fences are rendered as
  `<pre class="mermaid-src" data-mermaid="1"><code>…escaped source…</code></pre>`. The page
  renders them client-side with the bundled Mermaid at `securityLevel: 'strict'`, passing the
  element's `textContent` (never `innerHTML`).
  Clicking a rendered diagram opens it in a floating window (`assets/diagram.js`), which shows
  a clone of Mermaid's SVG and the source via `textContent`. Save PNG re-renders the source
  off-screen with `htmlLabels: false` and draws it on a canvas from a `data:` image; it needs
  no CSP change (`img-src data:`, `connect-src 'self'` for the bundled fonts).
- Sections of an orphaned pin are not in `sections`; their notes carry `"section": null` and
  `"anchor": "<key>"`, and the page lists them under "Orphaned".
- `notes` holds every note on the spec's anchors (open and resolved); replies have `parent_id`.
- `storage` is `file` or `stored` (no file: `source_path` is null; the page shows "stored in
  agtrack"). `status` is `draft|active|superseded|archived`; a retired spec (`superseded`,
  `archived`) refuses writes with `409 conflict`, `superseded_by` names its successor's ref
  (or null), and `retired` is `{"by", "at", "detail"}` from the retirement (null otherwise).
- `uncommitted` and `git_branch` describe the head revision: imported from a file that
  differed from HEAD, and the branch checked out then (null when detached or stored).
  `revisions` lists every revision with the same two fields, oldest first. An approval
  carries `uncommitted` for the revision it approved.

## GET /api/spec/{spec}/tasks

```json
{
  "links": [
    {"section": "tokens__rotation", "anchor": "grace-policy", "task_id": 12,
     "title": "Rotate refresh tokens", "status": "done", "claimed_by": "codex",
     "claim_expires_at": null, "kind": "implements", "blocked_by": [],
     "agreed_revision": 3, "stale": true}
  ],
  "coverage_gaps": [{"section": "sessions__idle_timeout", "number": "3.2",
                     "heading": "Idle timeout"}],
  "drift": [{"section": "tokens__rotation", "task_id": 12, "agreed_revision": 3,
             "head_revision": 6}]
}
```

## GET /api/spec/{spec}/diff?from=N&to=M

Section-level comparison of two revisions (the store's `SpecDiff`, as `agtrack spec diff`
prints it). Both parameters are optional revision numbers ≥ 1 (else `400 invalid_argument`):
`to` defaults to the head; `from` defaults to the approved revision when one exists and is
older than `to`, else `to - 1` — stepping further back past revisions that change no section
(lazy pinning adds a revision that only writes an id comment), so the default shows the last
real edit. An unknown revision is `404 not_found`. A spec with a single
revision returns `"from": 0` and no changes.

```json
{
  "from": 5, "to": 6, "head": 6, "approved_revision": 5,
  "versions": [{"n": 5, "imported_at": "…", "actor": "codex"}, {"n": 6, "…": "…"}],
  "changes": [
    {"change": "renamed", "slug": "tokens__rotation", "prior_slug": "tokens__refresh",
     "heading": "Rotation", "prior_heading": "Refresh", "number": "2.1", "prior_number": "2.1",
     "tier": "pin", "diff": "--- v5\n+++ v6\n@@ -1 +1 @@\n-…\n+…\n"},
    {"change": "new", "slug": "sessions__idle_timeout", "heading": "Idle timeout", "number": "3.2"},
    {"change": "removed", "slug": "sessions__legacy", "heading": "Legacy cookies"},
    {"change": "orphaned", "slug": "…", "anchor": "legacy-cookie-flag", "revision": 6}
  ]
}
```

- `change` ∈ `new|removed|orphaned|moved|renamed|changed`. `diff` (a unified diff of the
  section body, raw markdown) is present when the body changed; it is untrusted text and the
  page renders it with `textContent` only. `confidence` appears on fuzzy (`similar`) matches.
- `approved_revision` is null when the spec has never been approved.
- Each of `versions` also carries `git_branch` and `uncommitted`.

## GET /api/spec/{spec}/markdown?rev=N&pins=0|1

One revision's markdown as a download (`agtrack spec export`). `rev` defaults to the head;
`pins=0` drops the `<!-- agtrack:id … -->` lines (default `1`; a stored spec's pins are
generated from the store). Bad parameters are `400 invalid_argument`, an unknown revision
`404 not_found`. Authentication as every API call (the token header; the `?t=` query alone is
refused).

```
200 OK
Content-Type: text/markdown; charset=utf-8
Content-Disposition: attachment; filename="auth-r6.md"
Cache-Control: no-store
X-Content-Type-Options: nosniff
```

The file name is built from the slug (`[a-z0-9-]`, filtered again) and the revision number
only, never from the title. The page fetches it with the token header and saves it through a
blob URL.

## POST /api/spec/{spec}/note

Request — created from a browser selection:

```json
{"section": "tokens__rotation", "quote": "grace window of 60s",
 "prefix": "stays valid for a ", "suffix": " to absorb in-flight",
 "kind": "question", "body": "is 60s configurable per client?",
 "parent_id": null}
```

`kind` ∈ `note|question|decision|blocker|build-note`. `quote`, `prefix`, `suffix`,
`parent_id` optional. A reply (`parent_id` set) inherits its parent's section.

`scope` ∈ `quote|section|subtree|range|spec` (optional) and `span` (the path slug of a
range's last section) widen what a comment covers. When `scope` is absent it is inferred:
`range` when `span` is set, `spec` when `section` is empty, `quote` when `quote` is set,
else `section`. A quote on a `section`, `subtree` or `spec` comment, a range that runs
backwards and a range of one section are `400`. A range pins both ends, and its quote is
capped at 4 KiB (first and last 2 KiB joined by `…`). The note object carries `scope`, `span`,
`span_anchor` and `orphaned` (a range is orphaned when either end is).

Response `201`:

```json
{"note": { …note object as above… }, "pinned": "grace-policy",
 "file_modified": true}
```

`pinned` is the key minted by lazy pinning (null when the section was already pinned).

## POST /api/spec/{spec}/note/{id}/resolve

Request `{"note": "optional rationale"}` → `200 {"note": {…}}`.
Resolving an already-resolved note is a no-op returning the note.

## POST /api/spec/{spec}/note/{id}/reopen

Request `{}` → `200 {"note": {…}}`. Reopens the note and the replies its resolve cascaded
to (the viewer's Undo). Same authentication and `application/json` rule as every POST.

## POST /api/spec/{spec}/release

Manual mode: releases the accumulated comments to the waiting agent.
Request `{}` → `200 {"released": 2, "cursor": 2080}`. Releasing with nothing pending returns
`{"released": 0, …}`.

## POST /api/spec/{spec}/approve

Request `{"note": "ship it, keep the grace window configurable",
"build_notes": ["don't touch the billing migration in this pass"]}` →
`200 {"approval": {…}, "build_notes": [{…}]}`.
Approving the same revision twice returns the existing approval (double-click safe).

## GET /api/events?after=N&t=TOKEN&spec=REF

Server-sent events. One event per `events` row after cursor `N` relevant to the spec:

```
id: 2081
event: agtrack
data: {"id":2081,"action":"spec-note","actor":"alex","target":"tokens__rotation","detail":"…"}
```

Plus `event: ping` every 15s. The page re-fetches `/api/spec/{spec}` (and `/tasks`) on any
`agtrack` event, debounced.

## agtrack serve (browse mode)

```
agtrack serve [--as NAME] [--port N] [--idle DURATION] [--open] [--new|--restart] [-c CONTEXT]
```

### Reuse: `<db>.serve.json` and GET /api/ping

A running `agtrack serve` writes `<db path>.serve.json` (mode 0600) once it listens and
removes it on exit (idle timeout, SIGINT, SIGTERM):

```json
{"pid": 4242, "port": 41077, "token": "…", "as": "human",
 "build": "2.0.0-dev+23948826-1791345600", "db": "/home/u/.local/share/agtrack/agtrack.db",
 "root": "/home/u/code/orbiter", "started_at": "2026-10-07T04:14:01Z"}
```

`root` is the git toplevel the server was started in (empty outside a repository): where it
reads spec files and writes section pins back.

`GET /api/ping` (both modes; token in `X-Agtrack-Token` only) answers
`{"pid": 4242, "mode": "browse", "viewer": "human", "build": "…"}`. A later `agtrack serve` or
`spec serve` trusts the record only when that pid is alive and the ping returns the same pid;
anything else deletes the record as stale. `agtrack serve` with the same `--as` then prints the
running server's link and exits; `spec serve` prints `/s/<ctx/project/slug>?t=` on it, but
only when the invoking checkout's root equals the record's `root`, or when the spec's file is
not in the invoking checkout's repository. Otherwise (say, the server runs in another worktree
of the same repository, where pins would land) it starts its own viewer and prints one line
saying why. `--new` skips reuse; `serve --restart` stops the recorded server first.

### POST /api/shutdown

`agtrack serve --restart` stops the recorded server by asking it, not by signalling its pid.
Both modes; token in `X-Agtrack-Token` only (no cookie, no `?t=`), `Content-Type:
application/json` (body `{}`), else `403` / `415`; any other method is `405`. It answers
`202 {"stopping": true, "pid": 4242}`, then stops as on an idle timeout (the record is
removed). Only when the request fails (a server that predates the endpoint) does `--restart`
fall back to SIGTERM, and only while `GET /api/ping` still returns the recorded pid.

prints `serving agtrack at http://127.0.0.1:<port>/?t=<token>`. The session rules above are
unchanged: pages carry `?t=`, API calls the `X-Agtrack-Token` header, no cookie; the `Host`
check, CSP and 127.0.0.1-only bind apply, and every `POST` must be `application/json` (else
`415`). Unlike `spec serve`, the recorded `agtrack serve` listens on a fixed port (`config
serve.port`, default 7787) with a token saved in `<db>.serve.token` (mode 0600), so its link
survives restarts; `agtrack serve --rotate-token` replaces the token.

### Pages

- `GET /?t=TOKEN` — the browse app (`browse.html` + `browse.js` + `browse.css`, with the
  shared tokens in `base.css`). Views are hash routes: `#/`, `#/c/{ctx}`,
  `#/p/{ctx}/{project[:sub]}[?tab=tasks|specs|notes|prs|log&…filters]`, `#/t/{id}`,
  `#/notes?context=&project=&kind=`, `#/log?context=&project=&actor=&action=&since=&until=`.
  `#/rules?scope=global|context|project|task|proposed&ref=&all=1` and
  `#/lessons?scope=global|context|project|task&ref=&q=&retired=1` (agent-features H4).
- `GET /s/{spec}` — the spec viewer, unchanged. `{spec}` is any context-qualified spec ref,
  URL-escaped (`acme%2Forbiter%2Fauth`). `GET /api/spec/{spec}` then also carries
  `"serve": {"project": "acme/orbiter"}`; the viewer shows its "← agtrack" link only when
  that key is present. `/s/{spec}#{section-slug}` scrolls to the section.

### Attribution

Every browser write is attributed to `--as` (default `human`) through a second store on the
same connection; `serve` refuses to start when `--as` equals the serving actor. Writes run
the CLI's own verb handlers in-process (`task add`, `task set`, `task tag`, `task start`, …)
with `-f json`, so validation, events, idempotency receipts and error tokens are the CLI's,
and each write response is the JSON that verb prints. Reads return the rows `-f json`
prints for the corresponding verb.

### GET /api/events?after=N (no spec=)

In browse mode, omitting `spec=` streams **every** event row after `N`, each with
`task_id` and `project_id` added to the data shown above. `spec=REF` still narrows the stream
to one spec. The page re-fetches its current view on any `agtrack` event, debounced by
300 ms, and holds the refresh while a form control has focus or a dialog is open; text typed
into an unfocused form is a draft the re-render restores. The reads of such a refresh carry
`X-Agtrack-Refresh: 1`, and a `GET` with that header does not reset the idle timeout: only
what the human does counts as activity, so a tab left open on a busy store still lets the
server stop.

### Read endpoints

All are `GET`, JSON. `{ctx}` is a context name; `{project}` is a context-qualified project
ref, URL-escaped as one segment (`acme%2Forbiter%3Aapi`); `{id}` is a task id.

| Endpoint | Returns |
|---|---|
| `contexts` | `{"start", "viewer", "cursor", "contexts": [ctx ls --archived rows + "counts"], "log": [log --all-contexts -n 15], "notes": [open handoffs and blockers, all contexts]}`. `start` is the context the app opens on (`-c`, else the serving actor's current context); `cursor` is the newest event id. |
| `contexts/{ctx}` | `{"context": ctx show, "projects": project ls --archived, "specs": [spec summary]}` |
| `projects/{project}` | `{"project": project show, "path", "context", "short", "parents": [{kind, ref, name}], "pinned_by": [actor, …]}` |
| `projects/{project}/tasks?…` | `{"project", "tasks": [task ls rows + "blocked": bool + "stale_reason": string\|null]}` (`snoozed_until` marks a parked task). Filters, named as `task ls` flags: `status` (default `open`), `tag` (repeatable), `grep`, `since`, `order`, `limit`, `ready=1`, `blocked=1`, `unclaimed=1`, `direct=1` (exclude subprojects), `tags_all=1`; plus `claimed_by`, applied to the rows. |
| `projects/{project}/specs` | `[spec summary]` |
| `projects/{project}/notes?kind=` | `{"open": [open notes in the project and its subprojects], "notes": project notes (all, threaded by parent_id)}` |
| `projects/{project}/prs` | `[pr ls rows + "task_title"]` for the project's tasks |
| `tasks/{id}` | `{"task": task show -x (steps, notes, PRs, events), "project_path", "context", "deps": task deps, "artifacts": task artifact ls, "specs": [{section, kind, state, open_notes, spec, slug}]}` — `spec` is the context-qualified spec ref and `slug` the section to link to. | The task also carries `checkpoint` (the latest `task checkpoint --show`: `n`, `next`, `body`, `actor`, `created_at`, or `null`), `checkpoints` (`--history`, newest first), `evidence` (the closes' `--evidence` rows), `snoozed_until` / `snooze_note`, `claim_session` / `claim_last_seen`, and `stale_reason` / `age` (A2). Notes carry `acknowledged_at` / `acknowledged_by` once acknowledged. |
| `rules?scope=&ref=&all=` | `{"scope", "ref", "viewer", "approver": bool, "proposed_total", "rules": [rule rows]}`. `scope` is `global` (default), `context`, `project` or `task` (the others need `ref`: context name, project path, task id) and lists the effective rules narrowest first, as `rules` does; `all=1` adds proposed, revoked and expired. `scope=proposed` lists every proposed rule in any scope. `approver` is `store.IsApprover(--as)`; `proposed_total` backs the top-bar badge. A missing `ref` or an unknown scope is `400`. |
| `lessons?scope=&ref=&q=&retired=1` | `{"scope", "ref", "viewer", "lessons": [lesson rows with body, paths, cmds, topics]}`, ranked as `lessons -x`. `stale` is set when the lesson is unverified past `lessons.stale_days` (the page shows "unverified since"). `q` is a full-text search. |
| `notes?context=&project=&kind=` | Open notes across every context, or one context, or one project with its subprojects; `kind` is a comma list. Each note adds where it lives: `context`, `project`, `task_id`, `task_title`, `step`, `spec`, `spec_slug`, `anchor`. |
| `log?context=&project=&actor=&action=&since=&until=&task=&limit=` | `{"events": [log rows, newest first], "total"}`. Without `context` or `project` it covers every context. `limit` defaults to 50 and is clamped to 1–1000; above 1000, or not a number, is `400`. The page pages by raising it (**Load older**), up to 1000. |

A spec summary is `{"slug", "ref", "qualified_ref", "title", "status", "source_path",
"revision", "project", "approval": "approved"|"stale"|"none", "approval_revision",
"open_notes", "pending_comments"}`.

### Write endpoints

All are `POST` with `Content-Type: application/json`; each answers `200` with the JSON the
CLI verb prints. `idem` is a client-generated key (one per form, reused on retry): a
replay with the same key writes nothing and returns the first result.

| Endpoint | Body | CLI verb |
|---|---|---|
| `projects/{project}/tasks` | `{"title", "tags": [], "note", "steps": [], "idem"}` | `task add -p … --tag … --note … --step …` |
| `projects/{project}/notes` | `{"kind", "body", "idem"}` | `project note --kind` |
| `projects/{project}/log` | `{"body", "idem"}` | `log add -p` |
| `tasks/{id}/title` | `{"title", "expected"}` | `task set --title` |
| `tasks/{id}/tags` | `{"add": [], "remove": []}` | `task tag` / `task untag` in one transaction: an unknown tag in `remove` is `404` and nothing is written (returns `task show`) |
| `tasks/{id}/status` | `{"status": "todo"\|"in-progress"\|"done"\|"cancelled", "note"}` | `task reopen` / `start` / `done` / `cancel` |
| `tasks/{id}/release` | `{}` | `task release --force` |
| `tasks/{id}/block` | `{"on": "12"}` | `task block --on 12 --kind blocks` |
| `tasks/{id}/unblock` | `{"on": "12"}` | `task unblock --on 12` |
| `tasks/{id}/steps` | `{"steps": [], "idem"}` | `sub add` |
| `tasks/{id}/notes` | `{"kind", "body", "idem"}` | `task note --kind` |
| `tasks/{id}/log` | `{"body", "idem"}` | `log add -t` |
| `steps/{ref}/title` | `{"title", "expected"}` | `sub set --title` (`{ref}` is `12.3` or a subtask id) |
| `steps/{ref}/status` | `{"status", "note"}` | `sub reopen` / `start` / `done` / `cancel` |
| `notes/{id}/reply` | `{"body", "idem"}` | `note reply` |
| `notes/{id}/resolve` | `{"rationale"}` | `note resolve --note` |
| `notes/{id}/reopen` | `{}` | `note reopen` |
| `notes/{id}/ack` | `{"note"}` | `note ack [--note]` (handoff, blocker or question notes; not the same as resolving) |
| `tasks/{id}/snooze` | `{"until", "note"}` | `task snooze --until --note` (`until` is a date or a duration; a bad one is `400`) |
| `tasks/{id}/unsnooze` | `{}` | `task unsnooze` |
| `rules` | `{"scope", "scope_ref", "kind", "verb", "text", "path", "repo", "until", "quote", "hard", "overridable", "propose", "force", "idem"}` | `rule add` (`rule propose` when `propose` is true). `verb` is the verb of a deny or allow rule, or the check of a require rule. The CLI's rules apply: a deny, allow or hard rule needs `quote` (`400` otherwise), and an allow or hard rule from a viewer who is not an approver is stored as `proposed`. |
| `rules/{id}/approve` | `{"note"}` | `rule approve`. A viewer who is not an approver (config `rules.approvers`) gets `400` with `only an approver may approve a rule …`, and nothing is written. |
| `rules/{id}/revoke` | `{"note"}` | `rule revoke --note`; the note is required (`400`) |
| `lessons` | `{"scope", "scope_ref", "title", "body", "kind", "paths": [], "cmds": [], "topics": [], "force", "idem"}` | `lesson add` with `--path`, `--cmd`, `--topic` triggers |
| `lessons/{id}/verify` | `{"note"}` | `lesson verify --note` |
| `lessons/{id}/retire` | `{"note"}` | `lesson retire --note`; the note is required (`400`) |

`kind` ∈ `note|decision|handoff|blocker|question` (default `note`). There are no delete
endpoints, no claim-taking endpoint, and no project or context edits.

Rule and lesson text is plain text on the page: the bodies, quotes and titles are set with
`textContent` and only `http(s)://` URLs become links; HTML and Markdown are never rendered.

**Compare-and-set titles.** `expected` is the title the page last saw; it is required. The
store compares it with the stored title inside the write transaction, so no other write can
land between the check and the update. When the stored title differs, nothing is written and
the answer is `409`:

```json
{"error": "conflict", "message": "the task's title changed since the page loaded it",
 "current": "Rotate refresh tokens", "yours": "Rotate tokens on use"}
```

The page shows both and lets the human re-apply theirs (sending `expected: current`) or keep
the stored one.

## Errors

Non-2xx responses carry `{"error": "<token>", "message": "…"}` — the same tokens as the CLI's
structured errors (`not_found`, `invalid_argument`, `conflict`, …), plus `forbidden` (403),
`unsupported_media_type` (415).

## Security checklist (go-rewrite-spec §7.4)

- bind 127.0.0.1 only; token ≥32 bytes from crypto/rand, compared with
  `subtle.ConstantTimeCompare`; Host header validated; no CORS headers; CSP above; goldmark
  without unsafe HTML + sanitised output; Mermaid pinned and `securityLevel: 'strict'`;
  idle-timeout exit; every mutation through the same store, transactions, idempotency and
  attribution: browser actions are recorded as `spec serve --as NAME` / `agtrack serve --as
  NAME` (default `human`), through a second store on the same connection — never as the
  `--actor`/`AGTRACK_ACTOR` of the agent running the server, which would hide them from its
  `--actor-not self` watch. Both refuse to start when `--as` equals the serving actor.
- browse mode: every `/api/browse/` call needs the token header (there is no cookie);
  every write is a JSON `POST` built into a CLI verb from typed fields only (user text is
  passed as `--flag=value` or after `--`, never where it could parse as a flag); stored text
  is rendered with `textContent` and only `http(s)` URLs become links.
