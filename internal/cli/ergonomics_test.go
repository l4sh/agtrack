package cli

import (
	"strings"
	"testing"
)

// Section 9: describe takes a quoted multi-word path.
func TestDescribeQuotedPath(t *testing.T) {
	e := newEnv(t)
	for _, args := range [][]string{{"describe", "spec add"}, {"describe", "task", "artifact"}, {"describe", "agtrack task artifact"}} {
		if out := e.ok(args...); !strings.Contains(out, `"command": "`) {
			t.Errorf("%v:\n%s", args, out)
		}
	}
	e.fails(3, "describe", "spec nope")
}

// Section 9: task artifact accepts --branch/--commit/... and --pr.
func TestTaskArtifactFlagForm(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("task", "artifact", "1", "--branch", "feat/x", "--commit", "abc", "--pr", "https://github.com/acme/shop/pull/7")
	kinds := map[string]bool{}
	for _, a := range e.json("task", "artifact", "1").([]any) {
		kinds[obj(a)["kind"].(string)] = true
	}
	if !kinds["branch"] || !kinds["commit"] {
		t.Errorf("artifacts: %v", kinds)
	}
	if out := e.ok("pr", "ls", "-t", "1", "-f", "json"); !strings.Contains(out, "pull/7") {
		t.Errorf("pr not linked:\n%s", out)
	}
	errOut := e.fails(2, "task", "artifact", "1", "branch", "x", "--commit", "y")
	if !strings.Contains(errOut, "not both") {
		t.Errorf("mixed forms: %s", errOut)
	}
	if _, stderr, _ := e.run("task", "artifact", "1", "branch"); !strings.Contains(stderr, "--branch VALUE") {
		t.Errorf("usage error lacks an example: %s", stderr)
	}
}

// Section 9: note add is an alias for task note (and spec note for a section).
func TestNoteAddAlias(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("note", "add", "1", "first")
	e.ok("note", "add", "-t", "1", "--kind", "decision", "second")
	notes := e.json("task", "notes", "1").([]any)
	if len(notes) != 2 || obj(notes[1])["kind"] != "decision" {
		t.Errorf("notes: %v", notes)
	}
}

// Section 9: one note or log entry on several tasks, all or none.
func TestNoteAndLogOnSeveralTasks(t *testing.T) {
	e := continuityEnv(t)
	for _, title := range []string{"a", "b", "c"} {
		e.ok("task", "add", title)
	}
	e.ok("task", "note", "1,2,3", "merged into the feature branch")
	for _, id := range []string{"1", "2", "3"} {
		if n := len(e.json("task", "notes", id).([]any)); n != 1 {
			t.Errorf("#%s has %d notes", id, n)
		}
	}
	e.fails(3, "task", "note", "1,99", "x")
	if n := len(e.json("task", "notes", "1").([]any)); n != 1 {
		t.Errorf("a failed multi-note wrote to #1: %d notes", n)
	}
	e.ok("log", "add", "-t", "1", "-t", "2,3", "wave merged")
	for _, id := range []string{"1", "2", "3"} {
		if out := e.ok("log", "-t", id); !strings.Contains(out, "wave merged") {
			t.Errorf("#%s log:\n%s", id, out)
		}
	}
}

// Section 9: usage errors suggest the closest form.
func TestDidYouMean(t *testing.T) {
	e := continuityEnv(t)
	cases := map[string][]string{
		"did you mean `agtrack task`?":             {"taks", "ls"},
		"did you mean `agtrack task note`?":        {"task", "nite", "1", "x"},
		"did you mean --subtree":                   {"spec", "link", "a#b", "1", "--scope", "subtree"},
		"did you mean `agtrack task add … --tag`?": {"task", "add", "x", "--tagg", "y"},
	}
	for want, args := range cases {
		if _, stderr, code := e.run(args...); code != 2 || !strings.Contains(stderr, want) {
			t.Errorf("%v: exit %d\n%s", args, code, stderr)
		}
	}
	_, stderr, _ := e.run("-f", "json", "taks", "ls")
	if !strings.Contains(stderr, `"hint":"did you mean`) {
		t.Errorf("json error lacks hint: %s", stderr)
	}
}

// Section 9: task ls --spec filters by spec and by section (subtree links
// on an ancestor count).
func TestTaskLsSpec(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	commitIfDirty := func() {
		if strings.TrimSpace(git(t, e.repo, "status", "--porcelain")) != "" {
			e.commit()
		}
	}
	e.ok("task", "add", "rotation", "--spec", "auth#tokens__rotation")
	commitIfDirty()
	e.ok("task", "add", "sessions")
	e.ok("spec", "link", "auth#sessions", "2", "--subtree")
	commitIfDirty()
	e.ok("task", "add", "unlinked")
	ids := func(args ...string) string {
		return strings.TrimSpace(e.ok(append([]string{"task", "ls", "--ids"}, args...)...))
	}
	if got := ids("--spec", "auth"); got != "1\n2" {
		t.Errorf("--spec auth: %q", got)
	}
	if got := ids("--spec", "auth#tokens__rotation"); got != "1" {
		t.Errorf("--spec rotation: %q", got)
	}
	if got := ids("--spec", "auth#sessions__idle_timeout"); got != "2" {
		t.Errorf("--spec idle timeout (subtree of sessions): %q", got)
	}
}

// Review: a retry after the created task was deleted does not return another
// task that reused its id.
func TestIdemReceiptForgetsDeletedTarget(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "keep")
	e.ok("task", "add", "first", "--idem", "k1")
	e.ok("task", "rm", "2", "--force")
	e.ok("task", "add", "unrelated")
	out := e.ok("task", "add", "first", "--idem", "k1", "-q")
	if strings.TrimSpace(out) == "2" {
		if got := obj(e.json("task", "show", "2"))["title"]; got != "first" {
			t.Errorf("retry replayed an unrelated task: %v", got)
		}
	}
}

// Review (tests): note add with a spec section ref is spec note.
func TestNoteAddSpecAlias(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	e.ok("note", "add", "auth#tokens", "via the alias")
	if out := e.ok("spec", "notes", "auth"); !strings.Contains(out, "via the alias") {
		t.Errorf("spec note via alias missing:\n%s", out)
	}
}
