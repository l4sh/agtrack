package store

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/l4sh/agtrack/internal/errs"
	"github.com/l4sh/agtrack/internal/refs"
	"github.com/l4sh/agtrack/internal/row"
)

// --- meta / current scope ----------------------------------------------------
//
// D2: pins are scoped per actor. An actor's writes go to
// `current_<kind>:<actor>`; reads try that key, then the global key. The
// human, who usually sets no actor, keeps the global pin.
//
// D1: the project pin is only honoured when it lies inside the current
// context, and `ctx use` drops a project pin that does not, so the context
// and project pins can never describe two different places.

func (s *Store) getMeta(key string) (string, bool) {
	r := s.one("SELECT value FROM meta WHERE key = ?", key)
	if r == nil || r.IsNull("value") {
		return "", false
	}
	return r.Str("value"), true
}

func (s *Store) setMeta(key string, value *string) {
	if value == nil {
		s.exec("DELETE FROM meta WHERE key = ?", key)
		return
	}
	s.exec("INSERT INTO meta (key, value) VALUES (?,?) "+
		"ON CONFLICT(key) DO UPDATE SET value = excluded.value", key, *value)
}

// GetMeta reads a meta key.
func (s *Store) GetMeta(key string) (v string, ok bool, err error) {
	defer guard(&err)
	v, ok = s.getMeta(key)
	return v, ok, nil
}

// SetMeta writes (or with nil, deletes) a meta key.
func (s *Store) SetMeta(key string, value *string) (err error) {
	defer guard(&err)
	s.tx(func() { s.setMeta(key, value) })
	return nil
}

func (s *Store) scoped(base string) string {
	if s.Actor == "" {
		return base
	}
	return base + ":" + s.Actor
}

// sessionScoped is the key an agent's default (session) pin is written to:
// per actor and session when a session is known, else per actor.
func (s *Store) sessionScoped(base string) string {
	if s.Actor != "" && s.Session != "" {
		return base + ":" + s.Actor + ":" + s.Session
	}
	return s.scoped(base)
}

// pin reads a pin: this session's, then the actor's, then the global one.
func (s *Store) pin(base string) (string, bool) {
	if s.Actor != "" && s.Session != "" {
		if v, ok := s.getMeta(base + ":" + s.Actor + ":" + s.Session); ok && v != "" {
			return v, true
		}
	}
	if s.Actor != "" {
		if v, ok := s.getMeta(base + ":" + s.Actor); ok && v != "" {
			return v, true
		}
	}
	v, ok := s.getMeta(base)
	return v, ok && v != ""
}

func strp(v string) *string { return &v }

func (s *Store) currentContext() *row.Row {
	name, ok := s.pin("current_context")
	if !ok {
		return nil
	}
	if r := s.one("SELECT * FROM contexts WHERE name = ?", name); r != nil {
		return contextRow(r)
	}
	return nil
}

// CurrentContext is the pinned context, or nil.
func (s *Store) CurrentContext() (r *row.Row, err error) {
	defer guard(&err)
	return s.currentContext(), nil
}

// --- project resolution (docs/improvements-2026-12.md section 1) ---------------
//
// One resolver answers every command that needs a project and was given none:
// the cwd repo's project wins over any pin; then the session pin, the actor
// pin and the global (human) pin, each honoured only inside the current
// context and, for agent pins, only while younger than config pin.ttl.

// Project sources, reported as project_source.
const (
	SourceFlag       = "flag"
	SourceCwd        = "cwd"
	SourceSessionPin = "session-pin"
	SourceActorPin   = "actor-pin"
	SourcePin        = "pin"
)

// DefaultPinTTL is config pin.ttl when unset.
const DefaultPinTTL = 12 * time.Hour

// pinCandidate is one pin key that may name the project.
type pinCandidate struct {
	key    string
	source string
	ttl    bool // agent pins expire; the human's global pin does not
}

func (s *Store) pinCandidates() []pinCandidate {
	var out []pinCandidate
	if s.Actor != "" {
		if s.Session != "" {
			out = append(out, pinCandidate{"current_project:" + s.Actor + ":" + s.Session, SourceSessionPin, true})
		}
		out = append(out, pinCandidate{"current_project:" + s.Actor, SourceActorPin, true})
	}
	return out
}

func (s *Store) pinTTL() time.Duration {
	v, ok := s.getMeta("config:pin.ttl")
	if !ok || v == "" {
		return DefaultPinTTL
	}
	d, err := ParseTTL(v)
	if err != nil {
		return DefaultPinTTL
	}
	return d
}

// ParseTTL reads a pin.ttl value: 0, or a whole number of minutes, hours or
// days (30m, 12h, 2d).
func ParseTTL(v string) (time.Duration, error) {
	v = strings.TrimSpace(v)
	if v == "0" {
		return 0, nil
	}
	if len(v) < 2 {
		return 0, errs.New("expected 0 or a duration like 30m, 12h or 2d")
	}
	n, err := strconv.Atoi(v[:len(v)-1])
	if err != nil || n < 1 {
		return 0, errs.New("expected 0 or a duration like 30m, 12h or 2d")
	}
	switch v[len(v)-1] {
	case 'm':
		return time.Duration(n) * time.Minute, nil
	case 'h':
		return time.Duration(n) * time.Hour, nil
	case 'd':
		return time.Duration(n) * 24 * time.Hour, nil
	}
	return 0, errs.New("expected 0 or a duration like 30m, 12h or 2d")
}

// pinnedProject is the project the pins name, with its source and meta key;
// nil when no live pin lies in the current context. Expired pins add a
// notice when notify is set.
func (s *Store) pinnedProject(notify bool) (*row.Row, string, string) {
	ttl := s.pinTTL()
	for _, c := range s.pinCandidates() {
		value, ok := s.getMeta(c.key)
		if !ok || value == "" {
			continue
		}
		p := s.pinTarget(value)
		if p == nil {
			continue
		}
		if c.ttl && ttl > 0 {
			if at, ok := s.getMeta(c.key + ":at"); ok {
				if t, err := time.Parse(time.RFC3339, at); err == nil && refs.Now().Sub(t) > ttl {
					if notify {
						path := s.fullPath(p)
						s.notice(fmt.Sprintf("note: %s on %s expired (set or last used %s ago); renew it with `agtrack project use %s`",
							strings.ReplaceAll(c.source, "-", " "), path, roundAge(refs.Now().Sub(t)), path))
					}
					continue
				}
			}
		}
		return p, c.source, c.key
	}
	// An actor that has scoped itself (its own context pin) never falls
	// through to the human's global project pin: after `ctx use` drops the
	// actor's pin, an unqualified write must fail, not land in someone
	// else's project (design §4.5).
	if s.actorScoped() {
		return nil, "", ""
	}
	if value, ok := s.getMeta("current_project"); ok && value != "" {
		if p := s.pinTarget(value); p != nil {
			return p, SourcePin, "current_project"
		}
	}
	return nil, "", ""
}

// actorScoped reports whether the actor has pinned a context of its own (for
// this session or actor-wide): then the human's global project pin is not
// consulted (design §4.5).
func (s *Store) actorScoped() bool {
	if s.Actor == "" {
		return false
	}
	if _, ok := s.getMeta("current_context:" + s.Actor); ok {
		return true
	}
	if s.Session != "" {
		if _, ok := s.getMeta("current_context:" + s.Actor + ":" + s.Session); ok {
			return true
		}
	}
	return false
}

// pinTarget is the pinned project id's row, provided it lies in the current
// context (D1). A pin into another context is stale and ignored.
func (s *Store) pinTarget(value string) *row.Row {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return nil
	}
	p := s.one("SELECT * FROM projects WHERE id = ?", id)
	if p == nil {
		return nil
	}
	if ctx := s.scopeContext(); ctx != nil && ctx.Int("id") != p.Int("context_id") {
		return nil
	}
	return projectRow(p)
}

// cwdProject is the unique project linked to the cwd repo's origin (inside
// the -c context when one is given), and whether the cwd is a repo at all.
func (s *Store) cwdProject() (p *row.Row, inRepo bool, linked int) {
	remote := s.CwdRepo()
	if remote == "" {
		return nil, false, 0
	}
	matches := s.findProjectsByRepo(remote)
	if s.Context != "" {
		ctx := s.scopeContext()
		var kept []*row.Row
		for _, m := range matches {
			if ctx != nil && m.Int("context_id") == ctx.Int("id") {
				kept = append(kept, m)
			}
		}
		matches = kept
	}
	if len(matches) == 1 {
		return matches[0], true, 1
	}
	return nil, true, len(matches)
}

// resolveDefault is the one resolver. write marks a command that will file
// something: only then are pin disagreements and expiries reported, and only
// then does an unlinked repo honour project.unlinked_repo.
func (s *Store) resolveDefault(write bool) (*row.Row, string) {
	cwd, inRepo, linked := s.cwdProject()
	pin, source, key := s.pinnedProject(write)
	if cwd != nil {
		if write && pin != nil && pin.Int("id") != cwd.Int("id") {
			s.notice(fmt.Sprintf("note: pinned project %s ignored; this repo is linked to %s", s.fullPath(pin), s.fullPath(cwd)))
		}
		return cwd, SourceCwd
	}
	if pin == nil {
		return nil, ""
	}
	if write && inRepo && linked == 0 {
		if v, _ := s.getMeta("config:project.unlinked_repo"); v == "refuse" {
			fail(errs.New("this repo is not linked to any project and project.unlinked_repo is refuse: pass -p, or link it with `agtrack project repo add <ref> <url>`"))
		}
		s.notice(fmt.Sprintf("warning: this repo is not linked to any project; writing to pinned project %s (%s)", s.fullPath(pin), strings.ReplaceAll(source, "-", " ")))
	}
	if write {
		if key != "current_project" {
			s.touchPin(key)
		}
		s.pinUsed, s.pinPath = source, s.fullPath(pin)
	}
	return pin, source
}

func (s *Store) touchPin(key string) {
	s.setMeta(key+":at", strp(refs.NowISO()))
}

func (s *Store) notice(msg string) {
	for _, n := range s.Notices {
		if n == msg {
			return
		}
	}
	s.Notices = append(s.Notices, msg)
}

func roundAge(d time.Duration) string {
	switch {
	case d >= 48*time.Hour:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	case d >= time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
}

// currentProject is the project a read without --project scopes to.
func (s *Store) currentProject() *row.Row {
	p, _ := s.resolveDefault(false)
	return p
}

// projectPin reads the project pin value the actor would honour (for
// `ctx use`, which drops a pin that points elsewhere).
func (s *Store) projectPin() (string, bool) {
	for _, c := range s.pinCandidates() {
		if v, ok := s.getMeta(c.key); ok && v != "" {
			return v, true
		}
	}
	if s.actorScoped() {
		return "", false
	}
	v, ok := s.getMeta("current_project")
	return v, ok && v != ""
}

// ResolveDefaultProject is the project an omitted --project means, with its
// source (cwd, session-pin, actor-pin, pin); nil when there is none.
func (s *Store) ResolveDefaultProject(write bool) (r *row.Row, source string, err error) {
	defer guard(&err)
	r, source = s.resolveDefault(write)
	return r, source, nil
}

// fullPath is context/project[:sub], unambiguous across contexts.
func (s *Store) fullPath(p *row.Row) string {
	return s.projectPath(p)
}

// scopeContext is the context an invocation works in: an explicit -c wins
// over the pin (D1: a named scope is never overridden by a pin elsewhere).
func (s *Store) scopeContext() *row.Row {
	if s.Context != "" {
		// An explicit -c that names no context is an error, never "no
		// restriction" (which would let any pin through).
		return s.getContext(s.Context, true)
	}
	return s.currentContext()
}

// CurrentProject is the pinned project, or nil.
func (s *Store) CurrentProject() (r *row.Row, err error) {
	defer guard(&err)
	return s.currentProject(), nil
}

func (s *Store) useContext(name string) *row.Row {
	ctx := s.getContext(name, true)
	s.tx(func() {
		// The context pin lives at the same scope as the default project
		// pin: this session's when one is known. Only the project pin of that
		// same scope is dropped when it points into another context; a
		// sticky (actor-wide) pin elsewhere is left for the sessions using it.
		key := s.sessionScoped("current_context")
		s.setMeta(key, strp(ctx.Str("name")))
		pkey := s.sessionScoped("current_project")
		if value, ok := s.getMeta(pkey); ok && value != "" {
			id, _ := strconv.ParseInt(value, 10, 64)
			p := s.one("SELECT context_id FROM projects WHERE id = ?", id)
			if p == nil || p.Int("context_id") != ctx.Int("id") {
				s.setMeta(pkey, nil)
			}
		}
		s.event("context", ctx.Int("id"), "use", nil, 0, 0, "")
	})
	return ctx
}

// UseContext pins a context for this actor.
func (s *Store) UseContext(name string) (r *row.Row, err error) {
	defer guard(&err)
	return s.useContext(name), nil
}

func (s *Store) useProject(project *row.Row, sticky bool) *row.Row {
	pkey, ckey := s.sessionScoped("current_project"), s.sessionScoped("current_context")
	if sticky {
		pkey, ckey = s.scoped("current_project"), s.scoped("current_context")
	}
	s.tx(func() {
		s.setMeta(pkey, strp(strconv.FormatInt(project.Int("id"), 10)))
		if s.Actor != "" {
			s.touchPin(pkey)
		}
		if ctx := s.one("SELECT name FROM contexts WHERE id = ?", project.Int("context_id")); ctx != nil {
			s.setMeta(ckey, strp(ctx.Str("name")))
		}
		s.event("project", project.Int("id"), "use", nil, 0, project.Int("id"), "")
	})
	return project
}

// UseProject pins a project (and its context) so later commands can omit
// --project. An agent's pin is scoped to its session unless sticky (or no
// session is known); the cwd repo's project still wins over it.
func (s *Store) UseProject(project *row.Row, sticky bool) (r *row.Row, err error) {
	defer guard(&err)
	return s.useProject(project, sticky), nil
}

// defaultProject resolves an omitted --project for a write: the cwd repo's
// project, else a live pin, else fail (section 1 of the December 2026 spec).
func (s *Store) defaultProject() *row.Row {
	if p, _ := s.resolveDefault(true); p != nil {
		return p
	}
	fail(errs.New("no project given and none is current: pass --project or run `agtrack project use <ref>`"))
	return nil
}

// DefaultProject is the project an unqualified write lands in.
func (s *Store) DefaultProject() (r *row.Row, err error) {
	defer guard(&err)
	return s.defaultProject(), nil
}

// --- contexts ----------------------------------------------------------------

func (s *Store) getContext(name string, required bool) *row.Row {
	slug, err := refs.Slugify(name)
	if err != nil {
		fail(err)
	}
	r := s.one("SELECT * FROM contexts WHERE name = ?", slug)
	if r == nil {
		if required {
			fail(errs.NotFound("context", name, "no such context: %s", name))
		}
		return nil
	}
	return contextRow(r)
}

// GetContext looks a context up by name.
func (s *Store) GetContext(name string, required bool) (r *row.Row, err error) {
	defer guard(&err)
	return s.getContext(name, required), nil
}

func (s *Store) defaultContext() *row.Row {
	if ctx := s.currentContext(); ctx != nil {
		return ctx
	}
	rows := s.q("SELECT * FROM contexts WHERE archived = 0 ORDER BY id")
	switch {
	case len(rows) == 1:
		return contextRow(rows[0])
	case len(rows) == 0:
		fail(errs.New("no contexts yet: agtrack ctx add <name>"))
	}
	fail(errs.New("several contexts exist and none is current: pass --context or run `agtrack ctx use <name>`"))
	return nil
}

// GetContextID fetches a context by id.
func (s *Store) GetContextID(id int64) (r *row.Row, err error) {
	defer guard(&err)
	r = s.one("SELECT * FROM contexts WHERE id = ?", id)
	if r == nil {
		fail(errs.NotFound("context", fmt.Sprint(id), "no such context: %d", id))
	}
	return contextRow(r), nil
}

// DefaultContext is the context to use when a command did not name one.
func (s *Store) DefaultContext() (r *row.Row, err error) {
	defer guard(&err)
	return s.defaultContext(), nil
}

func (s *Store) contextOrDefault(name string) *row.Row {
	if name != "" {
		return s.getContext(name, true)
	}
	return s.defaultContext()
}

// CreateContext adds a context; the first one becomes current.
func (s *Store) CreateContext(name, title string) (r *row.Row, err error) {
	defer guard(&err)
	slug, e := refs.Slugify(name)
	if e != nil {
		fail(e)
	}
	if s.getContext(slug, false) != nil {
		fail(errs.Conflict("context already exists: %s", slug))
	}
	now := refs.NowISO()
	s.tx(func() {
		id := s.insert("INSERT INTO contexts (name, title, created_at, updated_at, uid) VALUES (?,?,?,?,?)",
			slug, nullable(title), now, now, NewUID())
		s.event("context", id, "created", slug, 0, 0, "")
		if _, ok := s.getMeta("current_context"); !ok {
			s.setMeta("current_context", strp(slug))
		}
	})
	return s.getContext(slug, true), nil
}

// ListContexts lists contexts by name with project and open-task counts.
func (s *Store) ListContexts(includeArchived bool) (out []*row.Row, err error) {
	defer guard(&err)
	sql := "SELECT c.*," +
		" (SELECT COUNT(*) FROM projects p WHERE p.context_id = c.id AND p.parent_id IS NULL) AS projects_n," +
		" (SELECT COUNT(*) FROM tasks t JOIN projects p ON p.id = t.project_id" +
		"  WHERE p.context_id = c.id AND t.status IN ('todo','in-progress')) AS open_n" +
		" FROM contexts c"
	if !includeArchived {
		sql += " WHERE c.archived = 0"
	}
	sql += " ORDER BY c.name"
	cur := ""
	if c := s.currentContext(); c != nil {
		cur = c.Str("name")
	}
	for _, r := range s.q(sql) {
		item := contextRow(r)
		item.Set("current", item.Str("name") == cur)
		item.Set("projects", r.Int("projects_n"))
		item.Set("open_tasks", r.Int("open_n"))
		out = append(out, item)
	}
	return out, nil
}

// contextRow is the context table's own columns, in v2 order (uid is
// internal and never printed).
func contextRow(r *row.Row) *row.Row {
	return pick(r, "id", "name", "title", "archived", "created_at", "updated_at")
}

func pick(r *row.Row, keys ...string) *row.Row {
	out := row.New()
	for _, k := range keys {
		out.Set(k, r.Get(k))
	}
	return out
}

// UpdateContext renames, retitles or (un)archives a context (D5: one tx).
func (s *Store) UpdateContext(name string, fields []Field) (r *row.Row, err error) {
	defer guard(&err)
	ctx := s.getContext(name, true)
	newName := ctx.Str("name")
	for _, f := range fields {
		if f.Name == "name" && f.Value != nil {
			newName = f.Value.(string)
		}
	}
	s.tx(func() {
		if _, e := s.execUpdate("contexts", ctx.Int("id"), fields); e != nil {
			fail(errs.Conflict("context already exists: %s", newName))
		}
		s.event("context", ctx.Int("id"), "updated", describeFields(fields), 0, 0, "")
		if newName != ctx.Str("name") {
			// Keep every pin naming the old context pointing at the renamed one.
			s.exec("UPDATE meta SET value = ? WHERE (key = 'current_context' OR key LIKE 'current_context:%') AND value = ?",
				newName, ctx.Str("name"))
		}
	})
	return contextRow(s.getContext(newName, true)), nil
}

func (s *Store) execUpdate(table string, id int64, fields []Field) (bool, error) {
	var sets []string
	var args []any
	for _, f := range fields {
		if f.Value == nil {
			continue
		}
		sets = append(sets, f.Name+" = ?")
		args = append(args, f.Value)
	}
	if len(sets) == 0 {
		return false, nil
	}
	args = append(args, refs.NowISO(), id)
	_, err := s.execC("UPDATE "+table+" SET "+strings.Join(sets, ", ")+", updated_at = ? WHERE id = ?", args...)
	return err == nil, err
}

// DeleteContext removes a context; with force, everything under it.
func (s *Store) DeleteContext(name string, force bool) (r *row.Row, err error) {
	defer guard(&err)
	ctx := s.getContext(name, true)
	projects := s.q("SELECT id FROM projects WHERE context_id = ?", ctx.Int("id"))
	if len(projects) > 0 && !force {
		fail(errs.Conflict("context %s still holds %d project(s); pass --force to delete everything under it",
			ctx.Str("name"), len(projects)))
	}
	s.tx(func() {
		var ids []int64
		for _, p := range projects {
			ids = append(ids, p.Int("id"))
		}
		s.purgeProjectTree(ids)
		s.clearPinIfGone(ids)
		s.purgePolymorphic("context", []int64{ctx.Int("id")})
		s.exec("DELETE FROM contexts WHERE id = ?", ctx.Int("id"))
		s.exec("DELETE FROM meta WHERE (key = 'current_context' OR key LIKE 'current_context:%') AND value = ?", ctx.Str("name"))
		s.event("context", ctx.Int("id"), "deleted", ctx.Str("name"), 0, 0, "")
	})
	return contextRow(ctx), nil
}
