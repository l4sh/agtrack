package cli

import (
	"strings"
	"testing"
)

func doctorTypes(t *testing.T, e *env, args ...string) map[string][]any {
	t.Helper()
	out := map[string][]any{}
	for _, f := range e.json(append([]string{"doctor"}, args...)...).([]any) {
		m := obj(f)
		out[m["type"].(string)] = append(out[m["type"].(string)], m["task"])
	}
	return out
}

// Section 11: resume's stale line is readable in plain output.
func TestResumeStaleLineIsReadable(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a", "--step", "s")
	e.ok("sub", "done", "1.1")
	out := e.ok("resume", "-p", "p")
	if strings.Contains(out, "&{") || strings.Contains(out, "map[") {
		t.Errorf("raw Go value in resume:\n%s", out)
	}
	if !strings.Contains(out, "all-steps-done (age ") || !strings.Contains(out, "0 open steps)") {
		t.Errorf("stale line missing:\n%s", out)
	}
	if out := e.ok("resume", "-p", "p", "--section", "stale"); strings.Contains(out, "map[") {
		t.Errorf("raw Go value in --section stale:\n%s", out)
	}
}

// Section 11: missing_pr skips deliberate no-PR deliveries.
func TestMissingPRSkipsNoPRDelivery(t *testing.T) {
	e := continuityEnv(t)
	for _, title := range []string{"plain", "none", "merged"} {
		e.ok("task", "add", title)
	}
	for _, id := range []string{"1", "2", "3"} {
		e.ok("task", "artifact", id, "branch", "feat/x"+id)
	}
	e.ok("pr", "none", "2", "--reason", "merged locally into develop")
	e.fails(2, "pr", "none", "1")
	e.ok("task", "done", "1", "2")
	e.ok("task", "done", "3", "--evidence", "merged:abc123")
	got := doctorTypes(t, e)["missing_pr"]
	if len(got) != 1 || got[0] != float64(1) {
		t.Errorf("missing_pr for %v, want only #1", got)
	}
}

// Section 11: doctor --fix lists, then applies, fixable findings; it acks
// only the actor's own handoffs.
func TestDoctorFix(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "finished", "--step", "s")
	e.ok("sub", "done", "1.1")
	e.ok("task", "add", "handed")
	e.ok("task", "start", "2")
	e.ok("task", "note", "2", "--kind", "handoff", "mine")
	e.ok("--actor", "other", "task", "note", "2", "--kind", "handoff", "theirs")

	dry := e.ok("doctor", "--fix")
	for _, want := range []string{"would run: agtrack task done 1", "would run: agtrack note ack 1", "(dry run; pass --yes to apply)"} {
		if !strings.Contains(dry, want) {
			t.Errorf("dry run lacks %q:\n%s", want, dry)
		}
	}
	if strings.Contains(dry, "note ack 2") {
		t.Errorf("dry run would ack someone else's handoff:\n%s", dry)
	}
	if got := obj(e.json("task", "show", "1"))["status"]; got != "in-progress" {
		t.Errorf("dry run changed #1: %v", got)
	}
	e.ok("doctor", "--fix", "--kind", "finished_parent_open", "--yes")
	if got := obj(e.json("task", "show", "1"))["status"]; got != "done" {
		t.Errorf("#1 not closed: %v", got)
	}
	if out := e.ok("doctor", "--fix", "--by", "self", "--yes"); !strings.Contains(out, "ran: agtrack note ack 1") {
		t.Errorf("own handoff not acked:\n%s", out)
	}
	types := doctorTypes(t, e)
	if len(types["unacked_handoff"]) != 1 {
		t.Errorf("the other actor's handoff should stay unacked: %v", types)
	}
	e.fails(2, "doctor", "--fix", "--kind", "missing_pr")
}

// Section 11: a commit already on a base branch of the recorded worktree
// counts as merged without a PR.
func TestMissingPRSkipsCommitOnBaseBranch(t *testing.T) {
	e := continuityEnv(t)
	repo := t.TempDir()
	git(t, repo, "init", "-q", "-b", "main")
	git(t, repo, "commit", "-q", "--allow-empty", "-m", "work")
	sha := strings.TrimSpace(git(t, repo, "rev-parse", "HEAD"))
	e.ok("task", "add", "merged locally")
	e.ok("task", "artifact", "1", "branch", "feat/x")
	e.ok("task", "artifact", "1", "worktree", repo)
	e.ok("task", "artifact", "1", "commit", sha)
	e.ok("task", "done", "1")
	if got := doctorTypes(t, e)["missing_pr"]; len(got) != 0 {
		t.Errorf("merged commit still reported: %v", got)
	}
}

// Review: doctor --fix inside batch writes to the batch's database (the env's
// --db, not the default) and relayed words survive batch.
func TestBatchDoctorFixAndRelay(t *testing.T) {
	e := continuityEnv(t)
	t.Setenv("AGTRACK_DB", t.TempDir()+"/default.db") // must stay untouched
	e.ok("task", "add", "finished", "--step", "s")
	e.ok("sub", "done", "1.1")
	lines, stderr, code := e.batch([]string{
		`{"argv":["doctor","--fix","--kind","finished_parent_open","--yes"]}`,
		`{"argv":["task","note","1","--said-by","dana","--quote","ship it","relayed"]}`,
	})
	if code != 0 {
		t.Fatalf("batch exit %d: %s %v", code, stderr, lines)
	}
	if got := obj(e.json("task", "show", "1"))["status"]; got != "done" {
		t.Errorf("fix did not land in the batch's database: %v", got)
	}
	n := e.json("task", "notes", "1").([]any)
	if last := obj(n[len(n)-1]); last["said_by"] != "dana" || last["said_quote"] != "ship it" {
		t.Errorf("relay dropped in batch: %v", last)
	}
}

// Review: stale_claim is released by --fix, and only while still stale.
func TestDoctorFixStaleClaim(t *testing.T) {
	e := continuityEnv(t)
	e.ok("task", "add", "a")
	e.ok("--actor", "other", "task", "claim", "1", "--ttl", "8h")
	e.sql(`UPDATE tasks SET claim_last_seen = '2020-01-01T00:00:00Z', claimed_at = '2020-01-01T00:00:00Z' WHERE id = 1`)
	if out := e.ok("doctor", "--fix", "--kind", "stale_claim", "--yes"); !strings.Contains(out, "ran: agtrack task release 1") {
		t.Errorf("stale claim not released:\n%s", out)
	}
	if got := obj(e.json("task", "show", "1"))["claimed_by"]; got != nil {
		t.Errorf("claim still held by %v", got)
	}
}
