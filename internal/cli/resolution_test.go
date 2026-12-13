package cli

import (
	"strings"
	"testing"
)

// resolutionEnv: two projects, shop linked to a remote, api not; the actor
// pins api.
func resolutionEnv(t *testing.T) (*env, *string) {
	e := newEnv(t)
	e.actor = "bot"
	e.ok("ctx", "add", "acme")
	e.ok("project", "add", "shop", "--repo", "https://github.com/acme/shop.git")
	e.ok("project", "add", "api")
	remote := ""
	cwdRepoProbe = func() string { return remote }
	return e, &remote
}

func taskProject(t *testing.T, e *env, id string) string {
	t.Helper()
	return obj(e.json("task", "show", id))["project"].(string) // short path
}

// Section 1: the cwd repo wins over a pin, and the pin note says so.
func TestCwdRepoWinsOverPin(t *testing.T) {
	e, remote := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	*remote = "git@github.com:acme/shop.git"
	_, stderr, code := e.run("--session", "s1", "task", "add", "x")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := taskProject(t, e, "1"); !strings.HasSuffix(got, "shop") {
		t.Errorf("filed into %s, want shop", got)
	}
	if !strings.Contains(stderr, "pinned project acme/api ignored; this repo is linked to acme/shop") {
		t.Errorf("no pin note: %q", stderr)
	}
	if strings.Contains(stderr, "filed in") {
		t.Errorf("a cwd write must not echo a pin: %q", stderr)
	}
}

// Section 1: resume and task add agree, and name the source.
func TestResumeAndWritesAgree(t *testing.T) {
	e, remote := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	for _, r := range []string{"", "git@github.com:acme/shop.git"} {
		*remote = r
		p := obj(e.json("--session", "s1", "resume"))
		id := strings.TrimSpace(e.ok("--session", "s1", "-q", "task", "add", "t"))
		if got := taskProject(t, e, id); p["project"] != "acme/"+got {
			t.Errorf("remote %q: resume says %v, task filed in %v", r, p["project"], got)
		}
		want := map[string]string{"": "session-pin", "git@github.com:acme/shop.git": "cwd"}[r]
		if p["project_source"] != want {
			t.Errorf("remote %q: project_source %v, want %s", r, p["project_source"], want)
		}
	}
	*remote = "git@github.com:acme/shop.git"
	if out := e.ok("--session", "s1", "resume"); !strings.Contains(out, "acme/shop (cwd repo)") {
		t.Errorf("plain resume does not name the source:\n%s", out)
	}
}

// Section 1: pins are per session; a pin write echoes where it filed.
func TestSessionPinsAreSeparate(t *testing.T) {
	e, _ := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	e.ok("--session", "s2", "project", "use", "shop")
	_, stderr, _ := e.run("--session", "s1", "task", "add", "one")
	e.ok("--session", "s2", "task", "add", "two")
	if got := taskProject(t, e, "1"); !strings.HasSuffix(got, "api") {
		t.Errorf("s1 filed into %s", got)
	}
	if got := taskProject(t, e, "2"); !strings.HasSuffix(got, "shop") {
		t.Errorf("s2 filed into %s", got)
	}
	if !strings.Contains(stderr, "→ filed in acme/api (session pin)") {
		t.Errorf("no filed echo: %q", stderr)
	}
	// A third session has no pin of its own and no sticky pin to fall back on.
	e.fails(1, "--session", "s3", "task", "add", "three")
	e.ok("--session", "s3", "project", "use", "api", "--sticky")
	e.ok("--session", "s4", "task", "add", "four")
	if got := taskProject(t, e, "3"); !strings.HasSuffix(got, "api") {
		t.Errorf("sticky pin not honoured: %s", got)
	}
}

// Section 1: agent pins expire after pin.ttl.
func TestPinExpires(t *testing.T) {
	e, _ := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	e.sql(`UPDATE meta SET value = '2020-01-01T00:00:00Z' WHERE key LIKE 'current_project:bot:s1:at'`)
	_, stderr, code := e.run("--session", "s1", "task", "add", "x")
	if code != 1 || !strings.Contains(stderr, "session pin on acme/api expired") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	e.ok("config", "set", "pin.ttl", "0")
	e.ok("--session", "s1", "task", "add", "x")
	e.fails(1, "config", "set", "pin.ttl", "soon")
}

// Section 1: an unlinked repo plus a pin warns, or refuses when configured.
func TestUnlinkedRepoWithPin(t *testing.T) {
	e, remote := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	*remote = "git@github.com:acme/scratch.git"
	_, stderr, code := e.run("--session", "s1", "task", "add", "x")
	if code != 0 || !strings.Contains(stderr, "not linked to any project; writing to pinned project acme/api") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	e.ok("config", "set", "project.unlinked_repo", "refuse")
	e.fails(1, "--session", "s1", "task", "add", "y")
	e.ok("--session", "s1", "task", "add", "y", "-p", "api")
}

// Review: a session's project pin and its context stay with that session;
// another session's `project use` in another context does not break it.
func TestSessionPinsAcrossContexts(t *testing.T) {
	e := newEnv(t)
	e.actor = "bot"
	e.ok("ctx", "add", "ca")
	e.ok("project", "add", "p1")
	e.ok("project", "add", "p3")
	e.ok("ctx", "add", "cb")
	e.ok("-c", "cb", "project", "add", "p2")
	e.ok("-c", "cb", "project", "add", "p4")
	e.ok("project", "use", "cb/p4", "--sticky")
	e.ok("--session", "s1", "project", "use", "ca/p1")
	e.ok("--session", "s2", "project", "use", "cb/p2")
	e.ok("--session", "s1", "task", "add", "x")
	e.ok("--session", "s2", "task", "add", "y")
	if got := obj(e.json("task", "show", "1"))["project"]; got != "p1" {
		t.Errorf("s1 filed into %v, want p1", got)
	}
	if got := obj(e.json("task", "show", "2"))["project"]; got != "p2" {
		t.Errorf("s2 filed into %v, want p2", got)
	}
	// ctx use in one session keeps the sticky pin for the others.
	e.ok("--session", "s3", "ctx", "use", "ca")
	e.ok("--session", "s5", "task", "add", "z")
	if got := obj(e.json("task", "show", "3"))["project"]; got != "p4" {
		t.Errorf("sticky pin lost after another session's ctx use: %v", got)
	}
	// An unknown -c is an error, not "any context".
	e.fails(3, "--session", "s1", "-c", "absent", "task", "add", "w")
}

// Review: resolved_by keeps its values; pin notices reach JSON users; check
// reads rules like a read, even under project.unlinked_repo refuse.
func TestResolutionCompat(t *testing.T) {
	e, remote := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	p := obj(e.json("--session", "s1", "resume"))
	if p["resolved_by"] != "pin" || p["project_source"] != "session-pin" {
		t.Errorf("resolved_by %v, project_source %v", p["resolved_by"], p["project_source"])
	}
	_, stderr, _ := e.run("--session", "s1", "-f", "json", "task", "add", "x")
	if !strings.Contains(stderr, `filed in acme/api (session pin)"}`) {
		t.Errorf("no JSON notice: %q", stderr)
	}
	e.ok("rule", "add", "deny", "push", "-p", "api", "--quote", "no pushes")
	*remote = "git@github.com:acme/scratch.git"
	e.ok("config", "set", "project.unlinked_repo", "refuse")
	if _, _, code := e.run("--session", "s1", "check", "push"); code != ExitCheckDeny {
		t.Errorf("check push exit %d, want deny", code)
	}
}

// Review: a `log add -t 1 --idem K` retry hashes as before -t became repeatable.
func TestLogAddIdemHashUnchanged(t *testing.T) {
	one := requestSHA([]string{"log", "add"}, map[string]any{"task": "1", "body": "x"}, "bot", "")
	list := requestSHA([]string{"log", "add"}, map[string]any{"task": []string{"1"}, "body": "x"}, "bot", "")
	if one != list {
		t.Errorf("single -t hashes differently: %s vs %s", one, list)
	}
}

// Review: next --claim stays in the resolved project, and a live claim of the
// same actor in another session needs --steal.
func TestNextClaimAndSessionClaims(t *testing.T) {
	e, _ := resolutionEnv(t)
	e.ok("task", "add", "in api", "-p", "api")
	e.ok("task", "add", "in shop", "-p", "shop")
	e.ok("--session", "s1", "project", "use", "shop")
	out := e.ok("--session", "s1", "next", "--claim", "--todo")
	if !strings.Contains(out, "in shop") {
		t.Errorf("next --claim left the pinned project:\n%s", out)
	}
	e.fails(4, "--session", "s2", "task", "claim", "2")
	e.ok("--session", "s2", "task", "claim", "2", "--steal")
	if got := obj(e.json("task", "show", "2"))["claim_session"]; got != "s2" {
		t.Errorf("claim_session %v", got)
	}
}

// Review (tests): a write through the pin refreshes its age, so a pin in use
// does not expire a TTL after `project use`.
func TestPinTouchedByWrites(t *testing.T) {
	e, _ := resolutionEnv(t)
	e.ok("--session", "s1", "project", "use", "api")
	e.sql(`UPDATE meta SET value = '2020-01-01T00:00:00Z' WHERE key = 'current_project:bot:s1:at'`)
	e.ok("config", "set", "pin.ttl", "0") // let the old pin through once
	e.ok("--session", "s1", "task", "add", "write through the pin")
	if at := e.q1(`SELECT value FROM meta WHERE key = 'current_project:bot:s1:at'`); at <= "2020-01-01T00:00:00Z" {
		t.Errorf("the write did not refresh the pin's age: %s", at)
	}
	e.ok("config", "set", "pin.ttl", "1h")
	e.ok("--session", "s1", "task", "add", "still pinned")
}
