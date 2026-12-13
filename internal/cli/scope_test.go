package cli

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// Comment scopes (docs/improvements-2026-12.md §5): section, subtree, range
// and whole-spec comments from the CLI, the fields they carry, and what
// `spec check` reports for a section they cover.
func TestSpecNoteScopes(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)

	sec := obj(obj(e.json("spec", "note", "auth#overview", "too terse"))["note"])
	if sec["scope"] != "section" || sec["span"] != nil {
		t.Errorf("section comment %v", sec)
	}
	sub := obj(obj(e.json("spec", "note", "auth#tokens", "--subtree", "--kind", "question", "who owns tokens?"))["note"])
	if sub["scope"] != "subtree" || sub["section"] != "tokens" {
		t.Errorf("subtree comment %v", sub)
	}
	res := obj(e.json("spec", "note", "auth#tokens__revocation..sessions", "--quote", "Revoking a refresh token", "these two disagree"))
	rng := obj(res["note"])
	if rng["scope"] != "range" || rng["section"] != "tokens__revocation" || rng["span"] != "sessions" || rng["orphaned"] != false {
		t.Errorf("range comment %v", rng)
	}
	// Both ends are pinned, in the file and in the store.
	src := e.read()
	for _, pin := range []string{"<!-- agtrack:id tokens-revocation -->", "<!-- agtrack:id sessions -->"} {
		if !strings.Contains(src, pin) {
			t.Errorf("range end not pinned: %s missing", pin)
		}
	}
	whole := obj(obj(e.json("spec", "note", "auth", "--kind", "blocker", "needs a threat model"))["note"])
	if whole["scope"] != "spec" || whole["section"] != nil || whole["orphaned"] != false {
		t.Errorf("whole-spec comment %v", whole)
	}
	if out := e.ok("spec", "note", "auth", "and a rollout plan"); !strings.Contains(out, "on auth (whole spec)") {
		t.Errorf("whole-spec output %q", out)
	}

	// Usage: bad combinations fail before anything is written.
	e.fails(2, "spec", "note", "auth#tokens..", "x")
	e.fails(2, "spec", "note", "auth#tokens..sessions", "--subtree", "x")
	if errOut := e.fails(1, "spec", "note", "auth#sessions..tokens", "x"); !strings.Contains(errOut, "runs forward") {
		t.Errorf("backwards range: %q", errOut)
	}
	if errOut := e.fails(1, "spec", "note", "auth#tokens..tokens", "x"); !strings.Contains(errOut, "two different sections") {
		t.Errorf("one-section range: %q", errOut)
	}
	if errOut := e.fails(1, "spec", "note", "auth#tokens", "--subtree", "--quote", "global", "x"); !strings.Contains(errOut, "quote") {
		t.Errorf("subtree with quote: %q", errOut)
	}

	// The whole-spec comments list with the rest and count as pending.
	all := list(e.json("spec", "notes", "auth"))
	if len(all) != 5 {
		t.Errorf("spec notes: %d, want 5: %v", len(all), all)
	}
	if out := e.ok("spec", "notes", "auth"); !strings.Contains(out, "(whole spec): needs a threat model") ||
		!strings.Contains(out, "tokens (and below): who owns tokens?") || !strings.Contains(out, "tokens__revocation..sessions: these two disagree") {
		t.Errorf("spec notes text:\n%s", out)
	}

	// spec check: a section sees its ancestors' subtree notes, ranges across
	// it, and whole-spec notes — not a sibling's own note.
	chk := obj(e.json("spec", "check", "auth#tokens__revocation"))
	covers := map[string]string{}
	for _, n := range list(chk["open_notes"]) {
		m := obj(n)
		covers[m["body"].(string)] = m["covers"].(string)
	}
	want := map[string]string{"who owns tokens?": "subtree", "these two disagree": "range", "needs a threat model": "spec", "and a rollout plan": "spec"}
	for body, how := range want {
		if covers[body] != how {
			t.Errorf("check covers %q as %q, want %q (all: %v)", body, covers[body], how, covers)
		}
	}
	if _, ok := covers["too terse"]; ok {
		t.Errorf("check lists another section's note: %v", covers)
	}
	if out := e.ok("spec", "check", "auth#tokens__revocation"); !strings.Contains(out, "4 unresolved notes") || !strings.Contains(out, "whole spec") ||
		!strings.Contains(out, "tokens (and below)") {
		t.Errorf("check text:\n%s", out)
	}
	// Sessions is the range's last section; its subsection is outside the range.
	chk = obj(e.json("spec", "check", "auth#sessions__idle_timeout"))
	for _, n := range list(chk["open_notes"]) {
		if b := obj(n)["body"]; b == "these two disagree" || b == "who owns tokens?" {
			t.Errorf("idle timeout covered by %q", b)
		}
	}
}

// A range quote is capped at 4 KiB in the store: the head and tail of a
// longer selection, joined by an ellipsis.
func TestRangeQuoteCapped(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	quote := "HEAD" + strings.Repeat("é", 4000) + strings.Repeat("x", 3000) + "TAIL"
	n := obj(obj(e.json("spec", "note", "auth#tokens..sessions", "--quote", quote, "long one"))["note"])
	got := n["quote"].(string)
	if len(got) > 4096 || !strings.HasPrefix(got, "HEAD") || !strings.HasSuffix(got, "TAIL") || !strings.Contains(got, "…") {
		t.Fatalf("quote of %d bytes: %.40q … %.40q", len(got), got, got[max(0, len(got)-40):])
	}
	if !utf8.ValidString(got) {
		t.Errorf("the cut split a rune: %q", got[2030:2070])
	}
	// Shifted by one byte, both cuts fall inside two-byte runes unless the
	// cap trims to a boundary.
	odd := "HEADx" + strings.Repeat("é", 4000) + strings.Repeat("ü", 3000) + "TAIL"
	n = obj(obj(e.json("spec", "note", "auth#tokens..sessions", "--quote", odd, "odd"))["note"])
	if q := n["quote"].(string); !utf8.ValidString(q) || len(q) > 4096 {
		t.Errorf("odd-offset cap: valid %v, %d bytes", utf8.ValidString(q), len(q))
	}
	// A quote within one section is not capped.
	n = obj(obj(e.json("spec", "note", "auth#tokens", "--quote", strings.Repeat("y", 5000), "x"))["note"])
	if len(n["quote"].(string)) != 5000 {
		t.Errorf("section quote capped to %d", len(n["quote"].(string)))
	}
}

// A range is orphaned when either end leaves the spec.
func TestRangeOrphanedByItsEnd(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	key := obj(obj(e.json("spec", "note", "auth#tokens..sessions__idle_timeout", "span"))["note"])["span_anchor"].(string)
	e.commit() // the pin lines
	src := e.read()
	e.edit(src[strings.Index(src, "<!-- agtrack:id "+key+" -->"):], "")
	e.ok("spec", "sync", "auth")
	n := obj(list(e.json("spec", "notes", "auth"))[0])
	if n["orphaned"] != true || n["section"] != "tokens" || n["span"] != nil || n["span_anchor"] != key {
		t.Errorf("range after its end left: %v", n)
	}
	if out := e.ok("spec", "notes", "auth"); !strings.Contains(out, "tokens..@"+key+": span") {
		t.Errorf("orphaned range label:\n%s", out)
	}
	// The orphaned anchor still accounts for the note.
	orph := list(e.json("spec", "orphans", "auth"))
	if len(orph) != 1 || obj(orph[0])["notes"].(float64) != 1 {
		t.Errorf("orphans %v", orph)
	}
}

// Whole-spec comments are held and released like section comments, and the
// watch line names the scope.
func TestSpecLevelNoteReleased(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	done := e.awaitAsync("spec", "watch", "auth", "--timeout", "5s", "--interval", "50ms")
	e.ok("spec", "note", "auth", "whole thing reads well")
	e.ok("spec", "note", "auth#tokens..sessions", "range remark")
	rel := obj(e.json("spec", "release", "auth"))
	if rel["released"].(float64) != 2 {
		t.Errorf("released %v, want 2", rel["released"])
	}
	e.ok("spec", "approve", "auth")
	out, _ := done()
	for _, want := range []string{"auth [spec]: whole thing reads well", "tokens..sessions [range]: range remark"} {
		if !strings.Contains(out, want) {
			t.Errorf("watch lacks %q:\n%s", want, out)
		}
	}
	// A reply on a whole-spec comment stays on the spec.
	id := strconv.Itoa(int(obj(list(e.json("spec", "notes", "auth"))[0])["id"].(float64)))
	r := obj(obj(e.json("spec", "note", "--reply", id, "thanks"))["note"])
	if r["scope"] != nil || r["parent_id"] == nil {
		t.Errorf("reply %v", r)
	}
}

// The viewer's reopen (undo of a one-step resolve) in both APIs is a JSON
// POST like every write: a form post is refused before anything changes.
func TestReopenRejectsFormPost(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	id := strconv.Itoa(int(obj(obj(e.json("spec", "note", "auth#tokens", "q"))["note"])["id"].(float64)))
	e.ok("note", "resolve", id)
	e.actor = "agent1"
	base := browseServer(t, e.env)
	for _, url := range []string{base + "/api/spec/w%2Forbiter%2Fauth/note/" + id + "/reopen", base + "/api/browse/notes/" + id + "/reopen"} {
		if r := call(t, "POST", url, "tok", "application/x-www-form-urlencoded", "x=1"); r.code != 415 {
			t.Errorf("%s form post: %d %s", url, r.code, r.body)
		}
		if r := call(t, "GET", url, "tok", "", ""); r.code == 200 {
			t.Errorf("%s GET changed state: %d", url, r.code)
		}
	}
	if obj(e.json("note", "show", id))["resolved_at"] == nil {
		t.Error("a refused reopen reopened the note")
	}
}

// Reopen needs the token header or the session cookie, in both APIs.
func TestReopenRequiresToken(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	id := strconv.Itoa(int(obj(obj(e.json("spec", "note", "auth#tokens", "q"))["note"])["id"].(float64)))
	e.ok("note", "resolve", id)
	e.actor = "agent1"
	base := browseServer(t, e.env)
	for _, url := range []string{base + "/api/spec/w%2Forbiter%2Fauth/note/" + id + "/reopen", base + "/api/browse/notes/" + id + "/reopen"} {
		for _, tok := range []string{"", "wrong"} {
			if r := call(t, "POST", url, tok, "application/json", `{}`); r.code != 403 {
				t.Errorf("%s with token %q: %d", url, tok, r.code)
			}
		}
		if r := call(t, "POST", url+"?t=tok", "", "application/json", `{}`); r.code != 403 {
			t.Errorf("%s with the token in the query: %d", url, r.code)
		}
	}
	if obj(e.json("note", "show", id))["resolved_at"] == nil {
		t.Fatal("an unauthenticated reopen reopened the note")
	}
	// With the token it works, and a note of another spec is not found.
	r := post(t, base+"/api/spec/w%2Forbiter%2Fauth/note/"+id+"/reopen", `{}`)
	if r.code != 200 || obj(r.json(t)["note"])["resolved_at"] != nil {
		t.Errorf("reopen: %d %s", r.code, r.body)
	}
	if r := post(t, base+"/api/spec/w%2Forbiter%2Fauth/note/99999/reopen", `{}`); r.code != 404 {
		t.Errorf("unknown note: %d", r.code)
	}
}

// One-step resolve from the viewer cascades to the replies; its undo puts
// the whole thread back. Scopes posted by the viewer are stored as sent.
func TestViewerResolveUndoAndScopes(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	e.actor = "agent1"
	base := browseServer(t, e.env)
	api := base + "/api/spec/w%2Forbiter%2Fauth"
	r := post(t, api+"/note", `{"section":"tokens","span":"sessions","quote":"Token lifetimes are global","body":"range"}`)
	if r.code != 201 || obj(r.json(t)["note"])["scope"] != "range" || obj(r.json(t)["note"])["span"] != "sessions" {
		t.Fatalf("range note: %d %s", r.code, r.body)
	}
	r = post(t, api+"/note", `{"scope":"spec","body":"whole"}`)
	if r.code != 201 || obj(r.json(t)["note"])["scope"] != "spec" {
		t.Fatalf("spec note: %d %s", r.code, r.body)
	}
	root := strconv.Itoa(int(obj(r.json(t)["note"])["id"].(float64)))
	if r := post(t, api+"/note", `{"scope":"subtree","section":"tokens","body":"sub"}`); r.code != 201 || obj(r.json(t)["note"])["scope"] != "subtree" {
		t.Fatalf("subtree note: %d %s", r.code, r.body)
	}
	if r := post(t, api+"/note", `{"scope":"subtree","section":"tokens","quote":"x","body":"sub"}`); r.code != 400 {
		t.Errorf("subtree with a quote: %d %s", r.code, r.body)
	}
	if r := post(t, api+"/note", `{"scope":"everything","body":"x"}`); r.code != 400 {
		t.Errorf("bad scope: %d %s", r.code, r.body)
	}
	if r := post(t, api+"/note", `{"parent_id":`+root+`,"body":"reply"}`); r.code != 201 {
		t.Fatalf("reply: %d %s", r.code, r.body)
	}
	if r := post(t, api+"/note/"+root+"/resolve", `{}`); r.code != 200 || obj(r.json(t)["note"])["resolved_at"] == nil {
		t.Fatalf("resolve: %d %s", r.code, r.body)
	}
	open := func() int {
		n := 0
		for _, x := range list(get(t, api).json(t)["notes"]) {
			if obj(x)["resolved_at"] == nil {
				n++
			}
		}
		return n
	}
	if n := open(); n != 2 {
		t.Errorf("after resolve %d open, want 2 (range and subtree)", n)
	}
	if r := post(t, api+"/note/"+root+"/reopen", `{}`); r.code != 200 || obj(r.json(t)["note"])["resolved_at"] != nil {
		t.Fatalf("reopen: %d %s", r.code, r.body)
	}
	if n := open(); n != 4 {
		t.Errorf("after undo %d open, want 4 (the reply restored too)", n)
	}
}
