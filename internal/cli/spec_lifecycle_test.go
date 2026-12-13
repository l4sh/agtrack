package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/l4sh/agtrack/internal/store"

	"github.com/l4sh/agtrack/internal/db"
)

// runIn runs agtrack with stdin.
func (e *env) runIn(stdin string, args ...string) (string, string, int) {
	var out, errb bytes.Buffer
	argv := append([]string{"--db", e.db}, args...)
	code := Run(argv, Streams{Out: &out, Err: &errb, In: strings.NewReader(stdin)})
	return out.String(), errb.String(), code
}

func TestSpecStoredLifecycle(t *testing.T) {
	e := newSpecEnv(t)
	src, err := os.ReadFile(e.file)
	if err != nil {
		t.Fatal(err)
	}
	// Without --from: a one-line title heading.
	out := e.ok("spec", "add", "--stored", "notes", "-p", "orbiter", "--title", "Team notes")
	if !strings.Contains(out, "notes  v1  1 sections indexed, stored in agtrack (no file)") {
		t.Errorf("add stored %q", out)
	}
	if got := e.ok("spec", "export", "notes"); got != "# Team notes\n" {
		t.Errorf("export %q", got)
	}
	// From stdin, the whole example spec.
	if out, errOut, code := e.runIn(string(src), "spec", "add", "--stored", "auth2", "-p", "orbiter", "--from", "-"); code != 0 {
		t.Fatalf("add --from -: %d %s %s", code, out, errOut)
	}
	info := obj(e.json("spec", "show", "auth2"))
	if info["storage"] != "stored" || info["source_path"] != nil || info["revision"] != float64(1) {
		t.Errorf("stored info %v", info)
	}
	if got := e.ok("spec", "export", "auth2"); got != string(src) {
		t.Errorf("export is not byte for byte the import")
	}
	// A note pins lazily in the store only: a new revision, no file anywhere.
	before := git(t, e.repo, "status", "--porcelain")
	if _, errOut, code := e.run("spec", "note", "auth2#tokens__revocation", "per device?"); code != 0 || !strings.Contains(errOut, "pinned this section as `tokens-revocation`") {
		t.Fatalf("note on stored: %d %s", code, errOut)
	}
	if strings.Contains(stderrOf(e, "spec", "note", "auth2#tokens__revocation", "again"), "modified") {
		t.Error("a stored spec's pin must not report a file write")
	}
	if after := git(t, e.repo, "status", "--porcelain"); after != before {
		t.Errorf("stored pin touched the repo: %q", after)
	}
	exported := e.ok("spec", "export", "auth2")
	if !strings.Contains(exported, "<!-- agtrack:id tokens-revocation -->\n### Revocation") {
		t.Errorf("export lacks the pin:\n%s", exported)
	}
	if noPins := e.ok("spec", "export", "auth2", "--no-pins"); strings.Contains(noPins, "agtrack:id") || !strings.Contains(noPins, "### Rotation") {
		t.Errorf("--no-pins:\n%s", noPins)
	}
	// An older revision gets the store's pins too: v1 is the import plus the
	// one generated pin line.
	pinned := strings.Replace(string(src), "### Revocation\n\nRevoking a refresh", "<!-- agtrack:id tokens-revocation -->\n### Revocation\n\nRevoking a refresh", 1)
	if v1 := e.ok("spec", "export", "auth2", "--rev", "1"); v1 != pinned {
		t.Errorf("--rev 1:\n%s", v1)
	}
	if v1 := e.ok("spec", "export", "auth2@1"); v1 != pinned {
		t.Errorf("@1 differs from --rev 1")
	}
	// sync needs --from for a stored spec, and --from is refused for a file spec.
	if errOut := e.fails(2, "spec", "sync", "auth2"); !strings.Contains(errOut, "--from") {
		t.Errorf("sync without --from %q", errOut)
	}
	e.ok("spec", "add", e.file)
	e.fails(2, "spec", "sync", "auth", "--from", e.file)
	e.fails(2, "spec", "add", e.file, "--from", e.file, "--slug", "x")
	edited := strings.Replace(exported, "14 days", "7 days", 1)
	path := filepath.Join(t.TempDir(), "next.md")
	if err := os.WriteFile(path, []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := e.ok("spec", "sync", "auth2", "--from", path); !strings.Contains(out, "imported v3") {
		t.Errorf("sync --from %q", out)
	}
	if out := e.ok("spec", "status"); !strings.Contains(out, "auth2  (stored)") || !strings.Contains(out, "stored") {
		t.Errorf("status %q", out)
	}
	if toc := e.ok("spec", "toc", "auth2"); !strings.Contains(toc, "(stored in agtrack, no file)") {
		t.Errorf("toc %q", toc)
	}
	// The exported file round-trips through spec add.
	rt := filepath.Join(e.repo, "specs", "auth2.md")
	e.ok("spec", "export", "auth2", "-o", rt)
	b, _ := os.ReadFile(rt)
	if string(b) != edited {
		t.Errorf("-o wrote something else")
	}
	e.ok("spec", "add", rt, "--slug", "roundtrip")
	if out := e.ok("spec", "show", "roundtrip#tokens-revocation"); !strings.HasPrefix(out, "Revoking a refresh token") {
		t.Errorf("the exported pin did not survive spec add: %q", out)
	}
}

func stderrOf(e *specEnv, args ...string) string {
	e.t.Helper()
	_, errs, code := e.run(args...)
	if code != 0 {
		e.t.Fatalf("%v: exit %d: %s", args, code, errs)
	}
	return errs
}

func TestSpecImportSizeCap(t *testing.T) {
	e := newSpecEnv(t)
	big := "# Big\n\n" + strings.Repeat("x", 4<<20) + "\n"
	_, errOut, code := e.runIn(big, "spec", "add", "--stored", "big", "-p", "orbiter", "--from", "-")
	if code != 1 || !strings.Contains(errOut, "4 MiB") {
		t.Errorf("stdin over the cap: %d %q", code, errOut)
	}
	path := filepath.Join(e.repo, "specs", "big.md")
	if err := os.WriteFile(path, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if errOut := e.fails(1, "spec", "add", path); !strings.Contains(errOut, "4 MiB") || !strings.Contains(errOut, "bytes") {
		t.Errorf("file over the cap %q", errOut)
	}
	e.fails(1, "spec", "add", "--stored", "big", "-p", "orbiter", "--from", path)
	// A file spec that grows past the cap is refused at sync too.
	e.ok("spec", "add", e.file)
	if err := os.WriteFile(e.file, []byte(e.read()+strings.Repeat("y", 4<<20)), 0o644); err != nil {
		t.Fatal(err)
	}
	e.fails(1, "spec", "sync", "auth")
	if n := e.q1("SELECT COUNT(*) FROM specs WHERE slug = 'big'"); n != "0" {
		t.Errorf("an oversized spec was created")
	}
}

func TestSpecExportRefusesOverwrite(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	if got := e.ok("spec", "export", "auth"); got != e.read() {
		t.Error("export to stdout is not byte for byte the file")
	}
	out := filepath.Join(t.TempDir(), "auth.md")
	if err := os.WriteFile(out, []byte("keep me\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if errOut := e.fails(4, "spec", "export", "auth", "-o", out); !strings.Contains(errOut, out) || !strings.Contains(errOut, "--force") {
		t.Errorf("refusal %q", errOut)
	}
	if b, _ := os.ReadFile(out); string(b) != "keep me\n" {
		t.Fatal("the existing file was changed")
	}
	if res := e.ok("spec", "export", "auth", "-o", out, "--force"); !strings.Contains(res, "wrote auth v1 to "+out) {
		t.Errorf("forced %q", res)
	}
	if b, _ := os.ReadFile(out); string(b) != e.read() {
		t.Error("forced export differs")
	}
	e.fails(2, "spec", "export", "auth", "--force")
	e.fails(3, "spec", "export", "auth", "--rev", "9")
}

func TestSpecMvRefusesOverwrite(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", "--stored", "plan", "-p", "orbiter", "--title", "Plan")
	target := filepath.Join(e.repo, "specs", "plan.md")
	if err := os.WriteFile(target, []byte("not mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if errOut := e.fails(4, "spec", "mv", "plan", target); !strings.Contains(errOut, target) || !strings.Contains(errOut, "--force") {
		t.Errorf("refusal %q", errOut)
	}
	if b, _ := os.ReadFile(target); string(b) != "not mine\n" {
		t.Fatal("spec mv overwrote a file")
	}
	if obj(e.json("spec", "show", "plan"))["storage"] != "stored" {
		t.Error("a refused move changed the spec")
	}
	fresh := filepath.Join(e.repo, "specs", "plan2.md")
	out := e.ok("spec", "mv", "plan", fresh)
	if !strings.Contains(out, "(file written)") {
		t.Errorf("mv %q", out)
	}
	if b, _ := os.ReadFile(fresh); string(b) != "# Plan\n" {
		t.Errorf("written %q", b)
	}
	info := obj(e.json("spec", "show", "plan"))
	if info["storage"] != "file" || info["source_path"] != "specs/plan2.md" || info["revision"] != float64(1) {
		t.Errorf("after mv %v", info)
	}
	e.ok("spec", "mv", "plan", target, "--force") // a stored spec only; this one has a file now
	if b, _ := os.ReadFile(target); string(b) != "not mine\n" {
		t.Fatal("a file spec's move must not write the file")
	}
	if info := obj(e.json("spec", "show", "plan")); info["revision"] != float64(2) || info["source_path"] != "specs/plan.md" {
		t.Errorf("moving onto different content imports it: %v", info)
	}
	// Back to the store: the file stays.
	e.ok("spec", "mv", "plan", "--stored")
	if _, err := os.Stat(target); err != nil {
		t.Error("--stored removed the file")
	}
	if info := obj(e.json("spec", "show", "plan")); info["storage"] != "stored" || info["source_path"] != nil {
		t.Errorf("--stored %v", info)
	}
	e.fails(2, "spec", "mv", "plan")
	e.fails(2, "spec", "mv", "plan", target, "--stored")
}

func TestSpecMoveRelocateRetire(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	e.ok("task", "add", "build it")
	e.ok("spec", "link", "auth#tokens__revocation", "1")
	e.ok("spec", "note", "auth#sessions", "who owns this?")
	// The new path must exist.
	moved := filepath.Join(e.repo, "docs", "auth.md")
	e.fails(3, "spec", "mv", "auth", moved)
	if err := os.MkdirAll(filepath.Dir(moved), 0o755); err != nil {
		t.Fatal(err)
	}
	git(t, e.repo, "mv", "specs/auth.md", "docs/auth.md")
	e.commit()
	e.file = moved
	rev := obj(e.json("spec", "show", "auth"))["revision"]
	out := e.ok("spec", "mv", "auth", moved)
	if !strings.Contains(out, "moved orbiter/auth:") || strings.Contains(out, "imported") {
		t.Errorf("mv %q", out)
	}
	if info := obj(e.json("spec", "show", "auth")); info["source_path"] != "docs/auth.md" || info["revision"] != rev {
		t.Errorf("after mv %v", info)
	}
	if n := len(list(e.json("spec", "notes", "auth"))); n != 1 {
		t.Errorf("notes after mv: %d", n)
	}
	if rows := list(e.json("spec", "stale", "auth")); len(rows) != 1 {
		t.Errorf("links after mv: %v", rows)
	}

	// Another project: the slug must be free there.
	e.ok("project", "add", "billing")
	e.ok("spec", "add", "--stored", "auth", "-p", "billing")
	if errOut := e.fails(4, "spec", "mv", "orbiter/auth", "-p", "billing"); !strings.Contains(errOut, "--slug NEW") {
		t.Errorf("slug taken %q", errOut)
	}
	e.ok("spec", "mv", "orbiter/auth", "-p", "billing", "--slug", "auth-core")
	if info := obj(e.json("spec", "show", "billing/auth-core")); info["project"] != "billing" || info["revision"] != rev {
		t.Errorf("moved project %v", info)
	}
	e.ok("spec", "mv", "billing/auth-core", "-p", "orbiter", "--slug", "auth")

	// The checkout moves: doctor finds the missing file, relocate fixes it.
	newRoot := filepath.Join(filepath.Dir(e.repo), filepath.Base(e.repo)+"-moved")
	if err := os.Rename(e.repo, newRoot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(newRoot, e.repo) })
	var found bool
	for _, f := range list(e.json("doctor")) {
		if obj(f)["type"] == "spec_missing_file" {
			found = true
			if !strings.Contains(obj(f)["suggested"].(string), "spec relocate --from-root") {
				t.Errorf("suggestion %v", f)
			}
		}
	}
	if !found {
		t.Error("doctor did not report spec_missing_file")
	}
	out = e.ok("spec", "relocate", "--from-root", e.repo, "--to-root", newRoot)
	// The recorded root has its symlinks resolved (macOS: /var is /private/var).
	parent, err := filepath.EvalSymlinks(filepath.Dir(e.repo))
	if err != nil {
		t.Fatal(err)
	}
	if recorded := filepath.Join(parent, filepath.Base(e.repo)); !strings.Contains(out, "orbiter/auth  "+recorded+" -> ") || strings.Contains(out, "not found") {
		t.Errorf("relocate %q", out)
	}
	for _, f := range list(e.json("doctor")) {
		if obj(f)["type"] == "spec_missing_file" {
			t.Errorf("still missing after relocate: %v", f)
		}
	}
	e.fails(3, "spec", "relocate", "--from-root", newRoot, "--to-root", filepath.Join(newRoot, "nope"))
	e.fails(2, "spec", "relocate", "--from-root", newRoot)

	// Retire: hidden, read-only, reversible.
	e.ok("spec", "add", "--stored", "auth-v3", "-p", "orbiter")
	if out := e.ok("spec", "retire", "auth", "--superseded-by", "auth-v3", "--note", "rewritten"); !strings.Contains(out, "is superseded by orbiter/auth-v3") {
		t.Errorf("retire %q", out)
	}
	if ls := e.ok("spec", "ls"); strings.Contains(ls, "auth ") && !strings.Contains(ls, "auth-v3") || strings.Contains(ls, "docs/auth.md") {
		t.Errorf("ls shows a retired spec: %q", ls)
	}
	if ls := e.ok("spec", "ls", "--all"); !strings.Contains(ls, "docs/auth.md") || !strings.Contains(ls, "superseded") {
		t.Errorf("ls --all %q", ls)
	}
	for _, args := range [][]string{
		{"spec", "note", "auth#sessions", "more"},
		{"spec", "link", "auth#sessions", "1"},
		{"spec", "sync", "auth"},
		{"spec", "approve", "auth"},
		{"spec", "build-note", "auth", "x"},
	} {
		if errOut := e.fails(4, args...); !strings.Contains(errOut, "orbiter/auth-v3") {
			t.Errorf("%v: %q", args, errOut)
		}
	}
	e.ok("spec", "show", "auth#sessions")
	e.ok("spec", "export", "auth")
	m := obj(obj(e.json("spec", "render", "auth"))["spec"])
	if m["status"] != "superseded" || m["superseded_by"] != "orbiter/auth-v3" || m["retired"] == nil {
		t.Errorf("model %v", m)
	}
	if !strings.Contains(obj(m["retired"])["detail"].(string), "rewritten") {
		t.Errorf("retired note %v", m["retired"])
	}
	e.ok("spec", "unretire", "auth")
	e.ok("spec", "note", "auth#sessions", "back")
	if info := obj(e.json("spec", "show", "auth")); info["status"] != "draft" || info["superseded_by"] != nil {
		t.Errorf("unretired %v", info)
	}
	e.ok("spec", "retire", "auth-v3")
	if info := obj(e.json("spec", "show", "auth-v3")); info["status"] != "archived" {
		t.Errorf("archived %v", info)
	}
	e.fails(1, "spec", "retire", "auth", "--superseded-by", "auth")
}

// Section 12: a section that only a branch's revision has can be linked, and
// stays drift until the head contains it.
func TestSpecLinkAtRevisionFromBranch(t *testing.T) {
	e := newSpecEnv(t)
	git(t, e.repo, "checkout", "-qb", "base")
	e.ok("spec", "add", e.file)
	git(t, e.repo, "checkout", "-qb", "feat/expiry")
	e.edit("### Revocation\n\nRevoking a refresh token", "### Expiry\n\nTokens expire.\n\n### Revocation\n\nRevoking a refresh token")
	e.ok("spec", "sync", "auth") // v2, from feat/expiry
	git(t, e.repo, "checkout", "-q", "base")
	e.edit("14 days", "7 days")
	e.ok("spec", "sync", "auth") // v3, from base: no Expiry
	versions := list(obj(obj(e.json("spec", "render", "auth"))["spec"])["revisions"])
	if obj(versions[1])["git_branch"] != "feat/expiry" || obj(versions[2])["git_branch"] != "base" {
		t.Errorf("revision branches %v", versions)
	}
	if out := e.ok("spec", "status"); !strings.Contains(out, "on base") {
		t.Errorf("status %q", out)
	}
	e.ok("task", "add", "expiry")
	e.fails(3, "spec", "link", "auth#tokens__expiry", "1")
	// From base, whose file lacks the section: linked, nothing written.
	before := e.read()
	_, errOut, code := e.run("spec", "link", "auth#tokens__expiry", "1", "--rev", "2")
	if code != 0 || !strings.Contains(errOut, "the head revision does not contain this section") {
		t.Fatalf("link --rev: %d %s", code, errOut)
	}
	if e.read() != before {
		t.Error("the base file was modified")
	}
	rows := list(e.json("spec", "stale", "auth"))
	r := obj(rows[0])
	if r["stale"] != true || r["in_head"] != false || r["agreed_revision"] != float64(2) || r["agreed_branch"] != "feat/expiry" {
		t.Errorf("stale row %v", r)
	}
	if out := e.ok("spec", "stale", "auth"); !strings.Contains(out, "not in head (section from feat/expiry)") {
		t.Errorf("stale %q", out)
	}
	// On the branch, a second link writes the pin into its file; syncing it
	// brings the section to head and ends the drift.
	git(t, e.repo, "checkout", "-q", "feat/expiry")
	e.ok("task", "add", "expiry docs")
	e.ok("spec", "link", "auth@2#tokens__expiry", "2", "--kind", "documents")
	if added := addedLines(t, strings.Replace(e.read(), "<!-- agtrack:id expiry -->\n", "", 1), e.read()); len(added) != 1 {
		t.Errorf("pin lines added %q", added)
	}
	if !strings.Contains(e.read(), "<!-- agtrack:id expiry -->\n### Expiry") {
		t.Fatalf("pin not written:\n%s", e.read())
	}
	e.ok("spec", "sync", "auth")
	for _, row := range list(e.json("spec", "stale", "auth")) {
		if obj(row)["stale"] != false || obj(row)["in_head"] != true {
			t.Errorf("after the branch sync %v", row)
		}
	}
	e.fails(2, "spec", "link", "auth@2#tokens__expiry", "1", "--rev", "3")
}

// Review: a refused write to a retired spec leaves no trace — no pin, no
// revision, no reply; and a sync of committed bytes clears uncommitted.
func TestRetiredSpecRefusalsWriteNothing(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	note := strings.TrimSpace(e.ok("-q", "spec", "note", "auth#overview", "first"))
	e.commit()
	before := e.read()
	rev := obj(e.json("spec", "show", "auth"))["revision"]
	e.ok("spec", "retire", "auth")
	e.fails(4, "spec", "note", "auth#tokens..sessions", "x")
	if e.read() != before {
		t.Errorf("a refused range comment changed the file:\n%s", e.read())
	}
	if got := obj(e.json("spec", "show", "auth"))["revision"]; got != rev {
		t.Errorf("a refused range comment published a revision: %v -> %v", rev, got)
	}
	e.fails(4, "note", "reply", note, "a reply on a retired spec")
}

func TestSyncOfCommittedBytesClearsUncommitted(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	src := e.read()
	if err := os.WriteFile(e.file, []byte(src+"\n## Extra\n\nmore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.ok("spec", "sync", "auth")
	e.ok("config", "set", "spec.require_commit", "true")
	e.fails(4, "spec", "approve", "auth")
	e.commit()
	e.ok("spec", "sync", "auth")
	e.ok("spec", "approve", "auth")
}

// Review: forced export replaces a symlink instead of writing through it; a
// stored->file move outside --repo-root creates nothing; a spec file that
// resolves outside its checkout is never pinned into.
func TestSpecFileWritesStayPut(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "out.md")
	if err := os.Symlink(victim, link); err != nil {
		t.Fatal(err)
	}
	e.ok("spec", "export", "auth", "-o", link, "--force")
	if b, _ := os.ReadFile(victim); string(b) != "keep me" {
		t.Errorf("export wrote through the symlink: %q", b)
	}
	if fi, _ := os.Lstat(link); fi.Mode()&os.ModeSymlink != 0 {
		t.Errorf("the symlink was not replaced")
	}

	e.ok("spec", "add", "--stored", "draft", "-p", "orbiter", "--title", "Draft")
	outside := filepath.Join(t.TempDir(), "sub", "draft.md")
	e.fails(1, "spec", "mv", "draft", outside, "--repo-root", e.repo)
	if _, err := os.Stat(outside); err == nil {
		t.Errorf("a refused move left %s behind", outside)
	}
}

// Review: undo reopens exactly the replies the resolve closed.
func TestUndoReopensOnlyCascadedReplies(t *testing.T) {
	e := newSpecEnv(t)
	e.actor = "bot"
	e.ok("spec", "add", e.file)
	root := strings.TrimSpace(e.ok("-q", "spec", "note", "auth#overview", "root"))
	r1 := strings.TrimSpace(e.ok("-q", "note", "reply", root, "own resolve"))
	r2 := strings.TrimSpace(e.ok("-q", "note", "reply", root, "cascaded"))
	e.ok("note", "resolve", r1)
	e.ok("note", "resolve", root)
	e.ok("note", "reopen", "--thread", root)
	state := func(id string) any { return obj(e.json("note", "show", id))["resolved_at"] }
	if state(root) != nil || state(r2) != nil {
		t.Errorf("root or cascaded reply still resolved")
	}
	if state(r1) == nil {
		t.Errorf("a reply resolved on its own was reopened by undo")
	}
}

// Review: `spec notes SPEC#last` shows a range's replies too; --no-pins keeps
// pin-like lines inside code fences.
func TestRangeRepliesAndFencedPins(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	root := strings.TrimSpace(e.ok("-q", "spec", "note", "auth#tokens..sessions", "range"))
	e.ok("note", "reply", root, "a reply")
	if out := e.ok("spec", "notes", "auth#sessions"); !strings.Contains(out, "a reply") {
		t.Errorf("range reply missing from the last section's notes:\n%s", out)
	}
}

func TestExportNoPinsKeepsFencedExample(t *testing.T) {
	e := newSpecEnv(t)
	src := "# Doc\n\n## Pins\n\n```md\n<!-- agtrack:id tokens -->\n## Tokens\n```\n"
	p := filepath.Join(e.repo, "doc.md")
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	e.commit()
	e.ok("spec", "add", p)
	if out := e.ok("spec", "export", "doc", "--no-pins"); !strings.Contains(out, "<!-- agtrack:id tokens -->") {
		t.Errorf("fenced example stripped:\n%s", out)
	}
}

// Review: relinking a range's last section into its first leaves a section
// comment, not a range of one section.
func TestRelinkCollapsesDegenerateRange(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	note := strings.TrimSpace(e.ok("-q", "spec", "note", "auth#tokens..tokens__rotation", "range"))
	e.commit()
	src := e.read()
	m := regexp.MustCompile(`<!-- agtrack:id ([a-z0-9-]+) -->\n### Rotation`).FindStringSubmatch(src)
	if m == nil {
		t.Fatalf("rotation not pinned:\n%s", src)
	}
	start := strings.Index(src, "<!-- agtrack:id "+m[1])
	end := strings.Index(src[start:], "### Revocation")
	e.edit(src[start:start+end], "")
	e.ok("spec", "sync", "auth")
	e.ok("spec", "relink", "auth#"+m[1], "--into", "tokens", "--kind", "merged")
	n := obj(e.json("note", "show", note))
	if n["scope"] != "section" || n["span_anchor_id"] != nil {
		t.Errorf("degenerate range kept: scope %v span %v", n["scope"], n["span_anchor_id"])
	}
}

// Review: a stored spec reuses a browse server running in any checkout.
func TestStoredSpecReusesAnyViewer(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", "--stored", "draft", "-p", "orbiter", "--title", "Draft")
	d, err := db.Open(e.db)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	c := &Ctx{S: store.New(d, "bot")}
	sp, err := c.S.ResolveSpec("draft", "")
	if err != nil {
		t.Fatal(err)
	}
	reuse, why, err := c.canReuseFor(&serveRecord{Root: "/elsewhere"}, sp, e.repo)
	if err != nil || !reuse {
		t.Errorf("stored spec not reused: %v %q %v", reuse, why, err)
	}
}

// Review: changing the front matter makes an approval stale.
func TestFrontMatterChangeStalesApproval(t *testing.T) {
	e := newSpecEnv(t)
	p := filepath.Join(e.repo, "fm.md")
	if err := os.WriteFile(p, []byte("---\nowner: dana\n---\n# FM\n\n## A\n\ntext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.commit()
	e.ok("spec", "add", p)
	e.ok("spec", "approve", "fm")
	if err := os.WriteFile(p, []byte("---\nowner: lee\n---\n# FM\n\n## A\n\ntext\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.commit()
	e.ok("spec", "sync", "fm")
	if got := obj(e.json("spec", "show", "fm"))["approval_stale"]; got != true {
		t.Errorf("approval_stale %v after a front-matter change", got)
	}
}

// Review: a spec created after a project was deleted does not inherit the
// deleted spec's comments or approval.
func TestDeletedProjectSpecNotesDoNotLeak(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("project", "add", "gone")
	e.ok("spec", "add", "--stored", "old", "-p", "gone", "--from", e.file)
	e.ok("spec", "note", "gone/old#overview", "an old comment")
	e.ok("spec", "approve", "gone/old")
	e.ok("project", "rm", "gone", "--force")
	e.ok("spec", "add", "--stored", "fresh", "-p", "orbiter", "--from", e.file)
	if n := len(list(e.json("spec", "notes", "fresh"))); n != 0 {
		t.Errorf("new spec shows %d inherited notes", n)
	}
	if a := obj(e.json("spec", "show", "fresh"))["approved"]; a != nil {
		t.Errorf("new spec inherited an approval: %v", a)
	}
}

// Review: a batch that rolls back leaves the spec file untouched; one that
// commits writes its pins (a range pins both ends).
func TestBatchPinWritesFollowCommit(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	e.ok("task", "add", "t")
	before := e.read()
	_, _, code := e.batch([]string{
		`{"argv":["spec","link","auth#tokens__rotation","1"]}`,
		`{"argv":["task","show","999"]}`,
	})
	if code == 0 {
		t.Fatalf("the failing batch succeeded")
	}
	if e.read() != before {
		t.Errorf("a rolled-back batch changed the file")
	}
	lines, stderr, code := e.batch([]string{
		`{"argv":["spec","note","auth#tokens..sessions","range in a batch"]}`,
		`{"argv":["spec","link","auth#tokens__rotation","1"]}`,
	})
	if code != 0 {
		t.Fatalf("batch: %d %s %v", code, stderr, lines)
	}
	if got := strings.Count(e.read(), "<!-- agtrack:id "); got < 3 {
		t.Errorf("committed batch wrote %d pins, want both range ends:\n%s", got, e.read())
	}
	e.commit()
	e.ok("spec", "sync", "auth")
}

// Review (tests): pins are written into an uncommitted file, and refused once
// the file changed after the head revision.
func TestPinOnUncommittedFile(t *testing.T) {
	e := newSpecEnv(t)
	e.ok("spec", "add", e.file)
	if err := os.WriteFile(e.file, []byte(e.read()+"\n## Draft\n\nnot committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.ok("spec", "sync", "auth")
	e.ok("spec", "note", "auth#sessions", "pin me")
	if !strings.Contains(e.read(), "<!-- agtrack:id ") {
		t.Errorf("no pin written into the uncommitted file")
	}
	if err := os.WriteFile(e.file, []byte(e.read()+"\nmore\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := e.fails(4, "spec", "note", "auth#tokens", "x"); !strings.Contains(out, "has changed since") {
		t.Errorf("changed file not refused: %s", out)
	}
}
