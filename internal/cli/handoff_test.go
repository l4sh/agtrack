package cli

import (
	"strings"
	"testing"

	"github.com/l4sh/agtrack/internal/db"
	"github.com/l4sh/agtrack/internal/store"
)

func noteByID(t *testing.T, e *env, task, id string) map[string]any {
	t.Helper()
	for _, n := range e.json("task", "notes", task).([]any) {
		if m := obj(n); m["id"] == float64(atoi(t, id)) {
			return m
		}
	}
	t.Fatalf("note %s not on #%s", id, task)
	return nil
}

func atoi(t *testing.T, s string) int {
	t.Helper()
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			t.Fatalf("not a number: %q", s)
		}
		n = n*10 + int(r-'0')
	}
	return n
}

// Section 10: a relayed statement records who said it and is shown so.
func TestRelayedNote(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("task", "note", "1", "--kind", "decision", "--said-by", "dana", "--quote", "ship it on friday", "release date agreed")
	n := noteByID(t, e, "1", "1")
	if n["said_by"] != "dana" || n["said_quote"] != "ship it on friday" {
		t.Errorf("relayed fields: %v", n)
	}
	if out := e.ok("task", "show", "1"); !strings.Contains(out, `dana (relayed by bot): "ship it on friday" — release date agreed`) {
		t.Errorf("task show:\n%s", out)
	}
	e.ok("log", "add", "-t", "1", "--said-by", "dana", "go ahead")
	e.fails(2, "task", "note", "1", "--quote", "x", "body")
}

// Section 10: a new handoff supersedes the same actor's earlier ones only.
func TestHandoffSupersedes(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("task", "note", "1", "--kind", "handoff", "first")
	e.ok("--actor", "other", "task", "note", "1", "--kind", "handoff", "theirs")
	e.ok("task", "note", "1", "--kind", "handoff", "second")
	if n := noteByID(t, e, "1", "1"); n["resolution"] != "superseded by note 3" {
		t.Errorf("first handoff: %v", n)
	}
	for _, id := range []string{"2", "3"} {
		if n := noteByID(t, e, "1", id); n["resolved_at"] != nil {
			t.Errorf("note %s resolved: %v", id, n)
		}
	}
}

// Section 10: picking a task up in a later session acks the actor's own
// handoffs; the session that wrote them does not.
func TestSelfHandoffAckedOnPickup(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("--session", "s1", "task", "start", "1")
	e.ok("--session", "s1", "task", "note", "1", "--kind", "handoff", "half done")
	e.ok("--session", "s1", "task", "claim", "1")
	if n := noteByID(t, e, "1", "1"); n["acknowledged_at"] != nil {
		t.Errorf("the writing session acked its own handoff: %v", n)
	}
	e.ok("--session", "s1", "task", "release", "1") // the first session is done
	e.ok("--session", "s2", "task", "claim", "1")
	if n := noteByID(t, e, "1", "1"); n["acknowledged_by"] != "bot" {
		t.Errorf("later session did not ack: %v", n)
	}
}

// Section 10: closing a task resolves agent handoffs, keeps the rest open
// and names them.
func TestDoneResolvesAgentHandoffs(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("task", "start", "1")
	e.ok("task", "note", "1", "--kind", "handoff", "agent handoff")
	e.ok("--actor", "human", "task", "note", "1", "--kind", "handoff", "human handoff")
	e.ok("task", "note", "1", "--kind", "question", "open question")
	_, stderr, code := e.run("task", "done", "1")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if n := noteByID(t, e, "1", "1"); n["resolution"] != "task closed" {
		t.Errorf("agent handoff: %v", n)
	}
	for _, id := range []string{"2", "3"} {
		if n := noteByID(t, e, "1", id); n["resolved_at"] != nil {
			t.Errorf("note %s resolved: %v", id, n)
		}
	}
	if !strings.Contains(stderr, "#1 still has open notes: 2 (handoff by human), 3 (question by bot)") {
		t.Errorf("no open-notes notice: %q", stderr)
	}
	// A handoff written with --close on the task itself survives the close.
	e.ok("task", "add", "b")
	e.ok("task", "start", "2")
	e.ok("task", "note", "2", "--kind", "handoff", "--close", "2", "follow up on the docs")
	if n := noteByID(t, e, "2", "4"); n["resolved_at"] != nil {
		t.Errorf("--close handoff resolved by its own close: %v", n)
	}
}

// Section 10: an approval given in chat is recorded as relayed.
func TestRelayedSpecApproval(t *testing.T) {
	e := newSpecEnv(t)
	e.actor = "bot"
	e.ok("spec", "add", e.file)
	e.ok("spec", "note", "auth#tokens", "--said-by", "dana", "rename this section")
	e.ok("spec", "approve", "auth", "--said-by", "dana", "--quote", "looks good, build it")
	a := obj(obj(e.json("spec", "show", "auth"))["approval"])
	if a["said_by"] != "dana" || a["said_quote"] != "looks good, build it" || a["by"] != "bot" {
		t.Errorf("approval: %v", a)
	}
	if out := e.ok("spec", "show", "auth"); !strings.Contains(out, "by dana (relayed by bot)") {
		t.Errorf("status:\n%s", out)
	}
}

// Review: an approval names the revision read; a relayed approval is always
// recorded, even after a plain one of the same revision.
func TestApproveRevisionAndRelayAfterPlain(t *testing.T) {
	e := newSpecEnv(t)
	e.actor = "bot"
	e.ok("spec", "add", e.file)
	d, err := db.Open(e.db)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ws := store.New(d, "bot")
	sp, _ := ws.ResolveSpec("auth", "")
	if _, _, err := ws.SpecApproveRevision(sp.Int("id"), 99, "", nil); err == nil {
		t.Errorf("approving a revision that is not the head succeeded")
	}
	e.ok("spec", "approve", "auth")
	e.ok("spec", "approve", "auth", "--said-by", "dana", "--quote", "go")
	if a := obj(obj(e.json("spec", "show", "auth"))["approval"]); a["said_by"] != "dana" {
		t.Errorf("relayed approval swallowed by the plain one: %v", a)
	}
}

// Review (tests): starting a task in a later session also acks the actor's
// own handoff.
func TestSelfHandoffAckedOnStart(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("--session", "s1", "task", "note", "1", "--kind", "handoff", "for later")
	e.ok("--session", "s2", "task", "start", "1")
	if n := noteByID(t, e, "1", "1"); n["acknowledged_by"] != "bot" {
		t.Errorf("start in a later session did not ack: %v", n)
	}
}
