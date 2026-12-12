package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/l4sh/agtrack/internal/errs"
	"github.com/l4sh/agtrack/internal/refs"
	"github.com/l4sh/agtrack/internal/render"
	"github.com/l4sh/agtrack/internal/row"
	"github.com/l4sh/agtrack/internal/store"
)

// parseDuration accepts Go durations (45m, 1h30m) plus d and w, and 0.
func parseDuration(v string) (time.Duration, error) {
	v = strings.TrimSpace(strings.ToLower(v))
	if v == "" || v == "0" || v == "none" {
		return 0, nil
	}
	if n := len(v); n > 1 && (v[n-1] == 'd' || v[n-1] == 'w') {
		num, err := strconv.Atoi(v[:n-1])
		if err == nil {
			unit := 24 * time.Hour
			if v[n-1] == 'w' {
				unit *= 7
			}
			return time.Duration(num) * unit, nil
		}
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, errs.New("cannot parse duration: %s (use 45m, 2h, 1d or 0)", v)
	}
	return d, nil
}

// --- claims ----------------------------------------------------------------------------

func taskClaim(c *Ctx) error {
	task, err := c.S.GetTask(c.Str("ref"), true)
	if err != nil {
		return err
	}
	ttl, err := parseDuration(c.Str("ttl"))
	if err != nil {
		return err
	}
	res, err := c.S.ClaimTask(task.Int("id"), ttl, c.Bool("steal"))
	if err != nil {
		return err
	}
	t := res.Task
	c.gitStart(t)
	c.ackHint(t.Int("project_id"), t.Int("id"))
	text := fmt.Sprintf("#%d claimed by %s", t.Int("id"), t.Str("claimed_by"))
	if exp := t.Str("claim_expires_at"); exp != "" {
		text += " until " + refs.FmtTS(exp, false, false)
	}
	if res.Stolen != "" {
		text += " (taken from " + res.Stolen + ")"
	}
	if exp := t.Str("claim_expires_at"); exp != "" && exp <= refs.ToUTCISO(refs.Now().Add(10*time.Minute)) {
		c.Hint(fmt.Sprintf("agtrack task claim %d --ttl 1h", t.Int("id")))
	}
	obj, _ := c.S.TaskDict(t)
	obj.Set("stolen_from", nilIfEmpty(res.Stolen))
	obj.Set("renewed", res.Renewed)
	return c.mutated(text, c.lean(obj, "task"))
}

func taskRelease(c *Ctx) error {
	task, err := c.S.GetTask(c.Str("ref"), true)
	if err != nil {
		return err
	}
	t, changed, err := c.S.ReleaseTask(task.Int("id"), c.Bool("force"))
	if err != nil {
		return err
	}
	text := fmt.Sprintf("#%d released", t.Int("id"))
	if !changed {
		text = fmt.Sprintf("#%d was not claimed", t.Int("id"))
	}
	return c.mutated(text, row.Of("id", t.Int("id"), "released", changed))
}

// ackHint points a claimer at an unacknowledged handoff on the task it just
// took (E3). Hint is first-wins, so any hint set earlier stays.
func (c *Ctx) ackHint(projectID, taskID int64) {
	notes, err := c.S.UnackedHandoffs(projectID, taskID)
	if err != nil {
		return
	}
	for _, n := range notes {
		if n.Str("kind") == "handoff" && n.Str("target_type") != "project" {
			c.Hint(fmt.Sprintf("agtrack note ack %d", n.Int("id")))
			return
		}
	}
}

// nextClaim folds find-and-take into one round trip: the first unclaimed,
// unblocked open task is claimed; losing a race to another agent moves on
// to the next candidate (design §4.6).
func nextClaim(c *Ctx, f store.TaskFilter) error {
	if c.Actor == "" {
		return errs.New("a claim needs an actor: set AGTRACK_ACTOR or pass --actor")
	}
	ttl, err := parseDuration(c.Str("ttl"))
	if err != nil {
		return err
	}
	f.Statuses = []string{"in-progress", "todo"}
	f.Unclaimed = true
	f.Ready = true
	f.Limit = 0
	// Tasks this actor already holds come first: resuming beats starting.
	mine, _, err := c.S.ListTasks(store.TaskFilter{Context: f.Context, Project: f.Project, AllContexts: f.AllContexts,
		Statuses: f.Statuses, ClaimedBy: c.Actor, Order: "status"})
	if err != nil {
		return err
	}
	candidates, _, err := c.S.ListTasks(f)
	if err != nil {
		return err
	}
	// A claim this actor holds from another live session is that session's
	// work, not a task to resume here (B1).
	var resumable []*row.Row
	for _, t := range mine {
		if claimMine(c, t) {
			resumable = append(resumable, t)
		}
	}
	for _, t := range append(resumable, candidates...) {
		res, err := c.S.ClaimDoable(t.Int("id"), ttl)
		if err != nil {
			if e, ok := errs.As(err); ok && e.Code == errs.ExitConflict {
				continue
			}
			return err
		}
		c.gitStart(res.Task)
		c.ackHint(res.Task.Int("project_id"), res.Task.Int("id"))
		obj, _ := c.S.TaskDict(res.Task)
		subs, _, _ := c.S.ListSubtasks(t.Int("id"), refs.OpenStatuses, 0)
		if c.structured() {
			obj = c.lean(obj, "task").(*row.Row)
			obj.Set("open_subtasks", nonNil(subs))
			return c.emitObject(obj)
		}
		if c.Quiet {
			c.println(t.Int("id"))
			return nil
		}
		c.printf("#%d %s %s  %s  (claimed by %s)\n", obj.Int("id"), obj.Str("mark"), obj.Str("project"), obj.Str("title"), claimLine(res.Task))
		for _, s := range subs {
			c.printf("    %-8s %s %s\n", s.Str("ref"), s.Str("mark"), s.Str("title"))
		}
		return nil
	}
	return errs.NotFound("task", "", "nothing to claim: every open task is claimed, blocked or done").WithToken("nothing_to_claim")
}

// --- dependencies ------------------------------------------------------------------------

func depTargets(c *Ctx) ([]int64, error) {
	var out []int64
	for _, ref := range splitTags(c.Strs("on")) {
		id, err := refs.ParseTaskRef(ref)
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	if len(out) == 0 {
		return nil, errs.Usage("the following arguments are required: --on")
	}
	return out, nil
}

func taskBlock(c *Ctx) error {
	task, err := c.S.GetTask(c.Str("ref"), true)
	if err != nil {
		return err
	}
	on, err := depTargets(c)
	if err != nil {
		return err
	}
	err = c.S.Tx(func() error {
		for _, id := range on {
			if _, err := c.S.AddDep(task.Int("id"), id, c.Str("kind"), c.Str("reason")); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return taskDepsOut(c, task, true)
}

func taskUnblock(c *Ctx) error {
	task, err := c.S.GetTask(c.Str("ref"), true)
	if err != nil {
		return err
	}
	on, err := depTargets(c)
	if err != nil {
		return err
	}
	err = c.S.Tx(func() error {
		for _, id := range on {
			if _, err := c.S.RemoveDep(task.Int("id"), id, c.Str("kind")); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return taskDepsOut(c, task, true)
}

func taskDeps(c *Ctx) error {
	task, err := c.S.GetTask(c.Str("ref"), true)
	if err != nil {
		return err
	}
	return taskDepsOut(c, task, false)
}

func taskDepsOut(c *Ctx, task *row.Row, mutation bool) error {
	deps, err := c.S.DepsOf(task.Int("id"))
	if err != nil {
		return err
	}
	dependents, err := c.S.Dependents(task.Int("id"))
	if err != nil {
		return err
	}
	if mutation && c.Quiet {
		return nil
	}
	if c.structured() {
		return c.emitObject(row.Of("task", task.Int("id"), "depends_on", deps, "dependents", dependents))
	}
	if c.Bool("count") || c.Bool("ids") {
		return c.emit(deps, "dep", len(deps))
	}
	if len(deps) == 0 && len(dependents) == 0 {
		c.printf("#%d has no dependencies\n", task.Int("id"))
		return nil
	}
	for _, d := range deps {
		state := "met"
		if d.Get("unmet") == true {
			state = "UNMET"
		} else if d.Str("kind") != "blocks" {
			state = d.Str("kind")
		}
		c.printf("#%d waits on #%d %s %s  [%s]\n", task.Int("id"), d.Int("depends_on_id"), refs.StatusMark[d.Str("status")], d.Str("title"), state)
	}
	for _, d := range dependents {
		c.printf("#%d %s %s waits on #%d  [%s]\n", d.Int("task_id"), refs.StatusMark[d.Str("status")], d.Str("title"), task.Int("id"), d.Str("kind"))
	}
	return nil
}

// --- artifacts ----------------------------------------------------------------------------

func taskArtifact(c *Ctx) error {
	task, err := c.S.GetTask(c.Str("ref"), true)
	if err != nil {
		return err
	}
	kind := c.Str("kind")
	// Section 9: `--branch X --commit Y` is the form agents guess.
	type pair struct{ kind, value string }
	var flagged []pair
	for _, k := range []string{"branch", "commit", "file", "url", "run", "worktree", "pr"} {
		for _, v := range c.Strs(k) {
			flagged = append(flagged, pair{k, v})
		}
	}
	if len(flagged) > 0 {
		if kind != "" {
			return errs.Usage("give the artifact either as KIND VALUE or as --KIND VALUE, not both (e.g. agtrack task artifact %d branch feat/x)", task.Int("id"))
		}
		show := func(ids []int64) error {
			out := []*row.Row{}
			for _, id := range ids {
				if a, err := c.S.GetArtifact(id); err == nil {
					out = append(out, a)
				}
			}
			if c.structured() {
				return c.emit(out, "artifact", len(out))
			}
			for _, a := range out {
				c.println(fmt.Sprintf("artifact %d: %s %s", a.Int("id"), a.Str("kind"), a.Str("value")))
			}
			if len(out) == 0 {
				c.println(fmt.Sprintf("task %d: pull request linked", task.Int("id")))
			}
			return nil
		}
		if done, err := c.replay(show); done {
			return err
		}
		ids, err := c.record("artifact", func() ([]int64, error) {
			var ids []int64
			for _, p := range flagged {
				if p.kind == "pr" {
					if _, err := c.S.AddPR(task, p.value, "", "open"); err != nil {
						return nil, err
					}
					continue
				}
				a, err := c.S.AddArtifact(task, p.kind, p.value, c.Str("label"))
				if err != nil {
					return nil, err
				}
				ids = append(ids, a.Int("id"))
			}
			return ids, nil
		})
		if err != nil {
			return err
		}
		return show(ids)
	}
	switch kind {
	case "", "ls":
		arts, err := c.S.Artifacts(task.Int("id"))
		if err != nil {
			return err
		}
		return c.emit(arts, "artifact", len(arts))
	case "rm":
		id, err := parseID(c.Str("value"))
		if err != nil {
			return err
		}
		if err := c.S.RemoveArtifact(task.Int("id"), id); err != nil {
			return err
		}
		return c.mutated(fmt.Sprintf("removed artifact %d", id), row.Of("deleted", "artifact", "id", id))
	}
	if !c.Has("value") {
		return errs.Usage("the following arguments are required: value (e.g. agtrack task artifact %d %s VALUE, or --%s VALUE)", task.Int("id"), kind, kind)
	}
	show := func(ids []int64) error {
		a, err := c.S.GetArtifact(ids[0])
		if err != nil {
			return err
		}
		return c.created("artifact", ids[0], a, "artifact")
	}
	if done, err := c.replay(show); done {
		return err
	}
	ids, err := c.record("artifact", func() ([]int64, error) {
		a, err := c.S.AddArtifact(task, kind, c.Str("value"), c.Str("label"))
		if err != nil {
			return nil, err
		}
		return []int64{a.Int("id")}, nil
	})
	if err != nil {
		return err
	}
	return show(ids)
}

// --- notes by id ------------------------------------------------------------------------

func noteID(c *Ctx) (int64, error) {
	return parseID(strings.TrimPrefix(c.Str("id"), "n"))
}

func noteResolve(c *Ctx) error {
	id, err := noteID(c)
	if err != nil {
		return err
	}
	wasOpen := false
	if n, err := c.S.GetNote(id); err == nil {
		wasOpen = n.IsNull("resolved_at")
	}
	n, changed, cascaded, err := c.S.ResolveNoteThread(id, c.Str("note"), false)
	if err != nil {
		return err
	}
	text := fmt.Sprintf("note %d resolved", id)
	if !wasOpen {
		text = fmt.Sprintf("note %d was already resolved", id)
	}
	switch cascaded {
	case 0:
	case 1:
		text += "; 1 reply resolved with it"
	default:
		text += fmt.Sprintf("; %d replies resolved with it", cascaded)
	}
	return c.mutated(text, row.Of("id", id, "resolved_at", n.Get("resolved_at"), "resolved_by", n.Get("resolved_by"), "changed", changed,
		"replies_resolved", int64(cascaded)))
}

func noteReopen(c *Ctx) error {
	id, err := noteID(c)
	if err != nil {
		return err
	}
	var changed bool
	if c.Bool("thread") {
		_, changed, err = c.S.ReopenNoteThread(id)
	} else {
		_, changed, err = c.S.ResolveNote(id, "", true)
	}
	if err != nil {
		return err
	}
	text := fmt.Sprintf("note %d reopened", id)
	if !changed {
		text = fmt.Sprintf("note %d is open", id)
	}
	return c.mutated(text, row.Of("id", id, "changed", changed))
}

func noteRm(c *Ctx) error {
	id, err := noteID(c)
	if err != nil {
		return err
	}
	if err := c.S.DeleteNote(id); err != nil {
		return err
	}
	return c.mutated(fmt.Sprintf("deleted note %d", id), row.Of("deleted", "note", "id", id))
}

func noteReply(c *Ctx) error {
	show := func(ids []int64) error {
		n, err := c.S.GetNote(ids[0])
		if err != nil {
			return err
		}
		return c.created("note", ids[0], row.Of("id", ids[0], "parent_id", n.Get("parent_id")), "note")
	}
	if done, err := c.replay(show); done {
		return err
	}
	id, err := noteID(c)
	if err != nil {
		return err
	}
	parent, err := c.S.GetNote(id)
	if err != nil {
		return err
	}
	// Threads stay one level deep in display; a reply to a reply joins the root.
	root := parent
	for !root.IsNull("parent_id") {
		if root, err = c.S.GetNote(root.Int("parent_id")); err != nil {
			return err
		}
	}
	ids, err := c.record("note", func() ([]int64, error) {
		n, err := c.S.AddNote(store.NewNote{TargetType: root.Str("target_type"), TargetID: root.Int("target_id"),
			Body: c.Str("body"), ParentID: root.Int("id"), Kind: "note"})
		if err != nil {
			return nil, err
		}
		return []int64{n.Int("id")}, nil
	})
	if err != nil {
		return err
	}
	return show(ids)
}

func noteShow(c *Ctx) error {
	id, err := noteID(c)
	if err != nil {
		return err
	}
	n, err := c.S.GetNote(id)
	if err != nil {
		return err
	}
	thread, err := c.S.NoteThread(id)
	if err != nil {
		return err
	}
	obj := n.Copy()
	obj.Delete("uid")
	obj.Set("replies", thread)
	var lines []string
	for _, r := range thread {
		lines = append(lines, fmt.Sprintf("%d %s %s: %s", r.Int("id"), refs.FmtTS(r.Str("created_at"), false, false), r.Str("actor"), r.Str("body")))
	}
	state := "open"
	if !n.IsNull("resolved_at") {
		state = "resolved by " + n.Str("resolved_by") + " " + refs.FmtTS(n.Str("resolved_at"), false, false)
		if n.Str("resolution") != "" {
			state += ": " + n.Str("resolution")
		}
	}
	if !n.IsNull("acknowledged_at") {
		state += "; acknowledged by " + n.Str("acknowledged_by") + " " + refs.FmtTS(n.Str("acknowledged_at"), false, false)
	} else if store.Ackable[n.Str("kind")] {
		state += "; not acknowledged"
	}
	return c.detail(obj, "note", []render.Section{
		{Label: "note", Value: fmt.Sprintf("%d [%s] on %s %d", id, n.Str("kind"), n.Str("target_type"), n.Int("target_id"))},
		{Label: "by", Value: n.Str("actor")},
		{Label: "created", Value: refs.FmtTS(n.Str("created_at"), false, false)},
		{Label: "state", Value: state},
		{Label: "quote", Value: n.Str("quote")},
		{Label: "body", Value: n.Str("body")},
		{Label: "replies", Value: lines},
	})
}

func notesOpen(c *Ctx) error {
	var projectIDs []int64
	var taskID int64
	switch {
	case c.Has("task"):
		t, err := c.S.GetTask(c.Str("task"), true)
		if err != nil {
			return err
		}
		taskID = t.Int("id")
	default:
		p, err := c.resolveProject(c.Str("project"), true)
		if err != nil {
			return err
		}
		if projectIDs, err = c.S.DescendantIDs(p.Int("id")); err != nil {
			return err
		}
	}
	var kinds []string
	if c.Has("kind") {
		for _, k := range strings.Split(c.Str("kind"), ",") {
			if k = strings.TrimSpace(k); k != "" {
				nk, err := normalizeNoteKind(k)
				if err != nil {
					return err
				}
				kinds = append(kinds, nk)
			}
		}
	}
	rows, err := c.S.OpenNotes(projectIDs, taskID, kinds)
	if err != nil {
		return err
	}
	if c.Bool("unacked") {
		rows = unackedOnly(rows)
	}
	return c.emit(rows, "note", len(rows))
}

func normalizeNoteKind(k string) (string, error) {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case "note", "decision", "handoff", "blocker", "question", "approval", "build-note":
		return k, nil
	case "build_note", "buildnote":
		return "build-note", nil
	}
	return "", errs.New("unknown note kind: %s (expected note, decision, handoff, blocker, question, approval or build-note)", k)
}

// --- config ---------------------------------------------------------------------------------

// configKey describes one known setting: its default and how a value is
// validated. Other features read these through store.Config.
type configKey struct {
	def     string
	allowed []string // enum values (compared lowercase); nil = use check
	check   func(v string) (string, error)
	fold    bool // lowercase the value before checking
}

func positiveDays(v string) (string, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n < 1 {
		return "", errs.New("expected a whole number of days, 1 or more")
	}
	return strconv.Itoa(n), nil
}

// actorList validates a comma separated list of actor names (case kept).
func actorList(v string) (string, error) {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p == "" {
			continue
		}
		if strings.ContainsAny(p, " \t") {
			return "", errs.New("actor names cannot contain whitespace: %q", p)
		}
		out = append(out, p)
	}
	if len(out) == 0 {
		return "", errs.New("expected at least one actor, comma separated")
	}
	return strings.Join(out, ","), nil
}

var boolValues = []string{"false", "true"}

var configKeys = map[string]configKey{
	"review.release":        {def: "manual", allowed: []string{"manual", "auto"}, fold: true},
	"actor.strict":          {def: "false", allowed: boolValues, fold: true},
	"actor.required":        {def: "false", allowed: boolValues, fold: true},
	"rules.approvers":       {def: store.DefaultApprovers, check: actorList},
	"next.stale_days":       {def: "7", check: positiveDays},
	"lessons.stale_days":    {def: "90", check: positiveDays},
	"git.auto":              {def: "true", allowed: boolValues, fold: true},
	"pin.ttl":               {def: "12h", check: pinTTL},
	"project.unlinked_repo": {def: "warn", allowed: []string{"warn", "refuse"}, fold: true},
	"spec.require_commit":   {def: "false", allowed: boolValues, fold: true},
	"serve.port":            {def: "7787", check: servePortValue},
}

// servePortValue validates config serve.port: 0 (random) or 1024-65535.
func servePortValue(v string) (string, error) {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || n != 0 && (n < 1024 || n > 65535) {
		return "", errs.New("serve.port: expected 0 (random) or a port from 1024 to 65535, got %q", v)
	}
	return strconv.Itoa(n), nil
}

// pinTTL validates config pin.ttl: 0 (never expire) or 30m, 12h, 2d.
func pinTTL(v string) (string, error) {
	v = strings.ToLower(strings.TrimSpace(v))
	if _, err := store.ParseTTL(v); err != nil {
		return "", err
	}
	return v, nil
}

// configOrder is the order `config get` lists settings in.
var configOrder = []string{"review.release", "actor.strict", "actor.required", "rules.approvers", "next.stale_days", "lessons.stale_days", "git.auto", "pin.ttl", "project.unlinked_repo", "spec.require_commit", "serve.port"}

const configKnown = "review.release, actor.strict, actor.required, rules.approvers, next.stale_days, lessons.stale_days, git.auto, pin.ttl, project.unlinked_repo, spec.require_commit, serve.port"

func configGet(c *Ctx) error {
	keys := []string{c.Str("key")}
	if keys[0] == "" {
		keys = configOrder
	}
	out := row.New()
	for _, k := range keys {
		spec, ok := configKeys[k]
		if !ok {
			return errs.New("unknown setting: %s (known: %s)", k, configKnown)
		}
		v, ok, err := c.S.GetMeta("config:" + k)
		if err != nil {
			return err
		}
		if !ok {
			v = spec.def
		}
		out.Set(k, v)
	}
	if c.structured() {
		return c.emitObject(out)
	}
	for _, k := range out.Keys() {
		if len(keys) == 1 && c.Str("key") != "" {
			c.println(out.Str(k))
		} else {
			c.printf("%s = %s\n", k, out.Str(k))
		}
	}
	return nil
}

func configSet(c *Ctx) error {
	k, v := c.Str("key"), c.Str("value")
	spec, ok := configKeys[k]
	if !ok {
		return errs.New("unknown setting: %s (known: %s)", k, configKnown)
	}
	if spec.fold {
		v = strings.ToLower(v)
	}
	if spec.allowed != nil {
		valid := false
		for _, a := range spec.allowed {
			valid = valid || a == v
		}
		if !valid {
			return errs.New("invalid value for %s: %s (expected %s)", k, v, strings.Join(spec.allowed, " or "))
		}
	} else {
		nv, err := spec.check(v)
		if err != nil {
			return errs.New("invalid value for %s: %s (%s)", k, v, err.Error())
		}
		v = nv
	}
	if err := c.S.SetMeta("config:"+k, &v); err != nil {
		return err
	}
	return c.mutated(k+" = "+v, row.Of(k, v))
}

// --- grammar / describe ------------------------------------------------------------------------

const grammarText = `agtrack grammar (one screen; ` + "`agtrack describe <cmd>`" + ` for any command's flags)

refs      project  [context/]project[:subproject]   orbiter, orbiter:api, work/orbiter, . (cwd git remote)
          task     12, #12            subtask  47 (id) or 12.3 (task 12, step 3)
          spec     auth, orbiter:api/auth          section  auth#tokens__rotation, auth#<pin>, auth@3#...
          note     41
status    todo | in-progress | done | cancelled   aliases: wip doing started / complete finished / cancel dropped
          filters: open, closed, all, comma lists (todo,done)
note kind note | decision | handoff | blocker | question   (spec: approval, build-note)
formats   -f table (default) | plain | tsv | json | jsonl | yaml   --fields a,b   -x   -q   --max-bytes N
scope     project pin is per actor (AGTRACK_ACTOR); ` + "`ctx use`" + ` drops a pin from another context;
          an unqualified write with no resolvable project fails, it never guesses
exit      0 ok  1 error  2 usage  3 not found  4 conflict  5 database  130 interrupted
          spec await/watch: 0 approved  10 comments  11 timeout  12 spec changed  13 channel lost
          watch --until stale: 14 a watched claim went quiet
          check: 0 allow  20 deny  21 hard deny  22 needs approval
errors    under -f json|yaml|jsonl: one object on stderr {"error","code","message","ref",...}
retries   --idem KEY on any create: a retry reprints the first result, never double-writes

the six commands an agent actually uses
  agtrack resume                          where am I: task, steps, notes, blockers, claims, recent log
  agtrack next --claim                    take the next doable task (skips claimed and blocked ones)
  agtrack task add "title" -p . --step "one" --step "two" --idem K
  agtrack sub start 12.1 / sub done 12.1  move a step (pulls a todo task into in-progress)
  agtrack task note 12 --kind handoff "what the next agent needs"
  agtrack log add -t 12 "milestone or blocker, and why"
  agtrack note ack 41                     take on a handoff (resolve closes it later); notes --unacked lists the waiting ones
  agtrack task note 12 --kind handoff --close 12.3 "…"   hand off and finish the step in one write
  agtrack claims --stale 15m              who holds what and who has gone quiet; task transfer 12 --to X hands one over

standing rules and lessons (scopes: -g global, -c CTX, -p REF, -t ID; default the cwd project)
  agtrack check push                      before commit/push/pr/release/install/delete/external-post; obey the exit code
  agtrack rule add deny push -p . --quote "the human's words"     the moment a human states a rule
  agtrack rules -p . / lessons -p .       what binds here; lessons --path FILE before editing an unfamiliar file
  agtrack lesson add "title" --path GLOB --cmd PREFIX --body "…"   a gotcha learned the hard way
  agtrack hooks print / pr sync           harness hook snippets; refresh PR states from the forge

waiting for a human or another agent (pick by harness)
  background notifications (Claude Code): run in the background, react per line
      agtrack spec watch <spec> --timeout 2h          one line per comment/approval, TERMINAL line at the end
      agtrack watch -p . --actor-not self --timeout 1h
  one completion only: background ` + "`agtrack spec await <spec> --until approval --timeout 2h`" + `
  no background tasks (one-shot runners): run ` + "`spec await`" + ` in the foreground; the turn ends waiting
  nothing waiting at all: the signal is durable; ` + "`agtrack resume`" + ` shows it next time
`

func cmdGrammar(c *Ctx) error {
	if c.structured() {
		return c.emitObject(row.Of("grammar", grammarText))
	}
	fmt.Fprint(c.Out, grammarText)
	return nil
}

func cmdDescribe(c *Ctx) error {
	p := NewParser()
	// `describe "spec add"` and `describe spec add` name the same command.
	var path []string
	for _, w := range c.Strs("command") {
		path = append(path, strings.Fields(w)...)
	}
	if len(path) > 0 && path[0] == "agtrack" {
		path = path[1:]
	}
	if len(path) > 0 && p.Find(path) == nil {
		return errs.NotFound("command", strings.Join(path, " "), "no such command: %s", strings.Join(path, " "))
	}
	schema := p.Describe(path)
	b, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return err
	}
	if c.Format == "yaml" {
		var generic any
		_ = json.Unmarshal(b, &generic)
		fmt.Fprint(c.Out, render.ToYAML(generic))
		return nil
	}
	c.Out.Write(b)
	fmt.Fprintln(c.Out)
	return nil
}
