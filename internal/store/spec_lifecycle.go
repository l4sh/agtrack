package store

// Spec lifecycle (docs/improvements-2026-12.md sections 3 and 4): export,
// move between files, the store and projects, relocate a moved checkout,
// retire and unretire, and the doctor's missing-file check.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/l4sh/agtrack/internal/errs"
	"github.com/l4sh/agtrack/internal/refs"
	"github.com/l4sh/agtrack/internal/row"
	"github.com/l4sh/agtrack/internal/spec"
)

// --- export ----------------------------------------------------------------------------

var pinLineRe = regexp.MustCompile(`^[ \t]*<!--[ \t]*agtrack:id[ \t]+[^ \t>]+[ \t]*-->[ \t]*\r?$`)

// stripPins drops every `<!-- agtrack:id … -->` line.
func stripPins(src []byte) []byte {
	lines := strings.SplitAfter(string(src), "\n")
	var b strings.Builder
	fence := ""
	for _, l := range lines {
		t := strings.TrimSpace(l)
		// Lines inside a fenced code block are content, even when they look
		// like a pin (a spec that documents the pin syntax keeps its example).
		if fence == "" && (strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")) {
			fence = t[:3]
		} else if fence != "" && strings.HasPrefix(t, fence) {
			fence = ""
		} else if fence == "" && pinLineRe.MatchString(strings.TrimSuffix(l, "\n")) {
			continue
		}
		b.WriteString(l)
	}
	return []byte(b.String())
}

// withStorePins inserts the pin comment of every anchored heading of a
// version that its text does not carry: a stored spec's pins live in the
// store, and an export must round-trip through `spec add`.
func (s *Store) withStorePins(v *row.Row, src []byte) []byte {
	doc, err := spec.Parse(src)
	if err != nil {
		return src
	}
	for _, sec := range s.versionSections(v.Int("id")) {
		key := sec.Str("pin")
		if key == "" || sec.Str("kind") != spec.KindHeading {
			continue
		}
		var target *spec.Section
		for i := range doc.Sections {
			if doc.Sections[i].PathSlug == sec.Str("path_slug") {
				target = &doc.Sections[i]
			}
		}
		if target == nil || target.PinKey != "" {
			continue
		}
		out, err := spec.InsertPin(src, target, key)
		if err != nil {
			continue
		}
		ndoc, err := spec.Parse(out)
		if err != nil {
			continue
		}
		src, doc = out, ndoc
	}
	return src
}

// SpecExport is the markdown of one revision (0 = head): byte for byte as
// imported, with a stored spec's pins generated from the store, or with
// every pin line dropped when pins is false.
func (s *Store) SpecExport(specID int64, rev int, pins bool) (slug string, n int64, body []byte, err error) {
	defer guard(&err)
	sp := s.specByID(specID)
	v := s.versionN(sp, rev)
	body = []byte(v.Str("body"))
	if pins && s.isStored(sp) {
		body = s.withStorePins(v, body)
	}
	if !pins {
		body = stripPins(body)
	}
	return sp.Str("slug"), v.Int("n"), body, nil
}

// --- move ------------------------------------------------------------------------------

// SpecMoveInput are the inputs of SpecMove. Path relocates the spec's file
// (a stored spec is written there first); ToStored drops the file and keeps
// the text in the store; Project and Slug re-home the spec.
type SpecMoveInput struct {
	Path, RepoRoot string
	ToStored       bool
	Force          bool // overwrite an existing file when a stored spec is written out
	Project        *row.Row
	Slug           string
}

// SpecMove relocates a spec, keeping its slug (unless Slug renames it),
// revisions, anchors, notes, approvals and task links. A file whose content
// differs from head is imported as the next revision, as `spec sync` would.
func (s *Store) SpecMove(specID int64, in SpecMoveInput) (out *row.Row, err error) {
	defer guard(&err)
	sp := s.specByID(specID)
	if in.ToStored && in.Path != "" {
		fail(errs.Usage("pass a new path or --stored, not both"))
	}
	if !in.ToStored && in.Path == "" && in.Project == nil && in.Slug == "" {
		fail(errs.Usage("spec mv needs a new path, --stored, --project or --slug"))
	}
	if in.RepoRoot != "" && in.Path == "" {
		fail(errs.Usage("--repo-root goes with a new path"))
	}
	from := s.specLocation(sp)
	projectID, slug := sp.Int("project_id"), sp.Str("slug")
	if in.Project != nil {
		projectID = in.Project.Int("id")
	}
	if in.Slug != "" {
		var e error
		if slug, e = refs.Slugify(in.Slug); e != nil {
			fail(e)
		}
	}
	if projectID != sp.Int("project_id") || slug != sp.Str("slug") {
		if s.one("SELECT id FROM specs WHERE project_id = ? AND slug = ? AND id <> ?", projectID, slug, specID) != nil {
			p := s.one("SELECT * FROM projects WHERE id = ?", projectID)
			e := errs.Conflict("spec slug %s is taken in %s; pass --slug NEW", slug, s.shortPath(projectRow(p)))
			e.Entity, e.Ref = "spec", slug
			fail(e)
		}
	}
	out = row.Of("spec", slug, "from", from, "wrote_file", false, "imported", nil)

	// Work out the file side before writing anything.
	var abs, root, rel string
	var src []byte
	var meta gitMeta
	if in.Path != "" {
		a, e := filepath.Abs(in.Path)
		if e != nil {
			fail(errs.New("invalid path %s: %v", in.Path, e))
		}
		abs = a
		if s.isStored(sp) {
			// stored -> file: write the export, never over an existing file
			// unless forced, and only after the destination is known to be
			// under --repo-root (nothing is created for a refused move).
			_, _, body, e := s.SpecExport(specID, 0, true)
			if e != nil {
				fail(e)
			}
			if _, e := os.Lstat(abs); e == nil && !in.Force {
				fail(errs.Conflict("%s already exists; pass --force to overwrite it", abs))
			}
			if in.RepoRoot != "" {
				root := realPath(in.RepoRoot)
				dest := filepath.Join(realPath(nearestDir(filepath.Dir(abs))), relBelow(nearestDir(filepath.Dir(abs)), abs))
				if r, e := filepath.Rel(root, dest); e != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
					fail(errs.New("%s is not under --repo-root %s", abs, root))
				}
			}
			if e := os.MkdirAll(filepath.Dir(abs), 0o755); e != nil {
				fail(errs.New("cannot create %s: %v", filepath.Dir(abs), e))
			}
			if e := writeNew(abs, body, in.Force); e != nil {
				fail(e)
			}
			out.Set("wrote_file", true)
		}
		src = readFile(abs)
		if _, e := spec.Parse(src); e != nil {
			fail(e)
		}
		if in.RepoRoot != "" {
			root = realPath(in.RepoRoot)
			r, e := filepath.Rel(root, realPath(abs))
			if e != nil || r == ".." || strings.HasPrefix(r, ".."+string(filepath.Separator)) {
				fail(errs.New("%s is not under --repo-root %s", abs, root))
			}
			rel = filepath.ToSlash(r)
		} else {
			root, rel, _ = locate(abs)
		}
		_, meta = gitState(root, rel)
	}

	s.tx(func() {
		now := refs.NowISO()
		switch {
		case in.ToStored:
			s.exec("UPDATE specs SET storage = 'stored', source_path = NULL, repo_root = NULL, updated_at = ? WHERE id = ?", now, specID)
		case in.Path != "":
			s.exec("UPDATE specs SET storage = 'file', source_path = ?, repo_root = ?, updated_at = ? WHERE id = ?", rel, root, now, specID)
		}
		if projectID != sp.Int("project_id") || slug != sp.Str("slug") {
			s.exec("UPDATE specs SET project_id = ?, slug = ?, updated_at = ? WHERE id = ?", projectID, slug, now, specID)
		}
		moved := s.specByID(specID)
		to := s.specLocation(moved)
		detail := fmt.Sprintf("%s: %s -> %s", sp.Str("slug"), from, to)
		if projectID != sp.Int("project_id") || slug != sp.Str("slug") {
			detail += fmt.Sprintf(" (now %s)", s.specRef(moved))
		}
		s.event("spec", specID, "spec-moved", detail, 0, projectID, now)
		out.Set("to", to)
	})
	if in.Path != "" {
		sp = s.specByID(specID)
		if h := s.headVersion(sp); h == nil || spec.SHA(src) != h.Str("sha256") {
			res := &ImportResult{File: rel, SHA: spec.SHA(src), Path: abs, Root: root}
			s.importRevision(sp, SpecSyncInput{}, src, meta, res)
			if res.Changed {
				out.Set("imported", res.Version)
			}
		}
	}
	info := s.specInfo(s.specByID(specID))
	out.Set("ref", info.Str("ref"))
	out.Set("storage", info.Str("storage"))
	out.Set("revision", info.Int("revision"))
	return out, nil
}

// writeNew writes a file, refusing to replace one unless force.
func writeNew(path string, data []byte, force bool) error {
	return WriteFileNew(path, data, force)
}

// WriteFileNew writes data to path. Without force an existing entry (file or
// symlink) is refused; with force the entry is replaced atomically by a
// rename, so a symlink at path is replaced itself and its target is never
// written through.
func WriteFileNew(path string, data []byte, force bool) error {
	if !force {
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			if errors.Is(err, fs.ErrExist) {
				return errs.Conflict("%s already exists; pass --force to overwrite it", path)
			}
			return errs.New("cannot write %s: %v", path, err)
		}
		if _, err := f.Write(data); err != nil {
			f.Close()
			os.Remove(path)
			return errs.New("cannot write %s: %v", path, err)
		}
		return f.Close()
	}
	if fi, err := os.Lstat(path); err == nil && fi.IsDir() {
		return errs.Conflict("%s is a directory", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".agtrack-*.tmp")
	if err != nil {
		return errs.New("cannot write %s: %v", path, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return errs.New("cannot write %s: %v", path, err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return errs.New("cannot write %s: %v", path, err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return errs.New("cannot write %s: %v", path, err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		os.Remove(tmp.Name())
		return errs.New("cannot write %s: %v", path, err)
	}
	return nil
}

// specLocation is where a spec lives, for messages: its file, or "stored".
func (s *Store) specLocation(sp *row.Row) string {
	if s.isStored(sp) || sp.Str("source_path") == "" {
		return "stored"
	}
	return filepath.Join(sp.Str("repo_root"), filepath.FromSlash(sp.Str("source_path")))
}

// SpecRelocate rewrites repo_root for every file spec under fromRoot (a
// directory that was renamed or moved) to the same place under toRoot, in
// one transaction.
// realAncestorPath resolves the symlinks of the longest existing prefix of
// an absolute path and keeps the rest as given.
func realAncestorPath(p string) string {
	rest := ""
	for dir := p; ; dir = filepath.Dir(dir) {
		if r, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(r, rest)
		}
		if parent := filepath.Dir(dir); parent == dir {
			return p
		}
		rest = filepath.Join(filepath.Base(dir), rest)
	}
}

func (s *Store) SpecRelocate(fromRoot, toRoot string) (out []*row.Row, err error) {
	defer guard(&err)
	from, e := filepath.Abs(fromRoot)
	if e != nil {
		fail(errs.New("invalid path %s: %v", fromRoot, e))
	}
	from = filepath.Clean(from)
	if fi, e := os.Stat(toRoot); e != nil || !fi.IsDir() {
		fail(errs.NotFound("directory", toRoot, "no such directory: %s", toRoot))
	}
	to := realPath(toRoot)
	froms := []string{from}
	if r := realAncestorPath(from); r != from {
		// The recorded root has its symlinks resolved (git reports it so),
		// and the old root is usually gone, so resolve what still exists
		// of it: /var/x on macOS was recorded as /private/var/x.
		froms = append(froms, r)
	}
	if from == to {
		fail(errs.Usage("--from-root and --to-root are the same directory"))
	}
	out = []*row.Row{}
	s.tx(func() {
		now := refs.NowISO()
		for _, sp := range s.q("SELECT * FROM specs WHERE storage = 'file' AND repo_root IS NOT NULL ORDER BY id") {
			old := filepath.Clean(sp.Str("repo_root"))
			var next string
			for _, f := range froms {
				if old == f {
					next = to
				} else if strings.HasPrefix(old, f+string(filepath.Separator)) {
					next = to + old[len(f):]
				}
			}
			if next == "" {
				continue
			}
			s.exec("UPDATE specs SET repo_root = ?, updated_at = ? WHERE id = ?", next, now, sp.Int("id"))
			s.event("spec", sp.Int("id"), "spec-moved", fmt.Sprintf("%s: repo root %s -> %s", sp.Str("slug"), old, next), 0, sp.Int("project_id"), now)
			_, statErr := os.Stat(filepath.Join(next, filepath.FromSlash(sp.Str("source_path"))))
			out = append(out, row.Of("spec", sp.Str("slug"), "ref", s.specRef(sp), "from", old, "to", next, "file_exists", statErr == nil))
		}
	})
	return out, nil
}

// --- retire ----------------------------------------------------------------------------

// SpecRetire marks a spec superseded (with a successor) or archived
// (without). A retired spec is hidden from `spec ls` and refuses writes.
func (s *Store) SpecRetire(specID, successorID int64, note string) (out *row.Row, err error) {
	defer guard(&err)
	sp := s.specByID(specID)
	if successorID == specID {
		fail(errs.New("a spec cannot supersede itself"))
	}
	status, succ, detail := "archived", any(nil), sp.Str("slug")+" archived"
	if successorID != 0 {
		ss := s.specByID(successorID)
		status, succ = "superseded", successorID
		detail = fmt.Sprintf("%s superseded by %s", sp.Str("slug"), s.specRef(ss))
	}
	if note = strings.TrimSpace(note); note != "" {
		detail += ": " + note
	}
	s.tx(func() {
		now := refs.NowISO()
		s.exec("UPDATE specs SET status = ?, superseded_by = ?, updated_at = ? WHERE id = ?", status, succ, now, specID)
		s.event("spec", specID, "spec-retired", detail, 0, sp.Int("project_id"), now)
	})
	return s.specInfo(s.specByID(specID)), nil
}

// SpecUnretire reverses SpecRetire: the spec is active again if it was ever
// approved, else a draft.
func (s *Store) SpecUnretire(specID int64) (out *row.Row, changed bool, err error) {
	defer guard(&err)
	sp := s.specByID(specID)
	if !retired(sp) {
		return s.specInfo(sp), false, nil
	}
	status := "draft"
	if s.latestApproval(sp) != nil {
		status = "active"
	}
	s.tx(func() {
		now := refs.NowISO()
		s.exec("UPDATE specs SET status = ?, superseded_by = NULL, updated_at = ? WHERE id = ?", status, now, specID)
		s.event("spec", specID, "spec-unretired", fmt.Sprintf("%s is %s again", sp.Str("slug"), status), 0, sp.Int("project_id"), now)
	})
	return s.specInfo(s.specByID(specID)), true, nil
}

// SpecRetirement is the latest retirement of a retired spec (who, when,
// why), or nil.
func (s *Store) specRetirement(sp *row.Row) any {
	if !retired(sp) {
		return nil
	}
	e := s.one("SELECT actor, at, detail FROM events WHERE target_type = 'spec' AND target_id = ? AND action = 'spec-retired' ORDER BY id DESC LIMIT 1", sp.Int("id"))
	if e == nil {
		return nil
	}
	return row.Of("by", e.Get("actor"), "at", e.Str("at"), "detail", e.Get("detail"))
}

// --- doctor ----------------------------------------------------------------------------

// SpecsMissingFile lists file specs, not retired, whose file no longer
// exists at repo_root/source_path: in one project, one context, or all.
func (s *Store) SpecsMissingFile(project *row.Row, context string, allContexts bool) (out []*row.Row, err error) {
	defer guard(&err)
	q := "SELECT sp.* FROM specs sp JOIN projects p ON p.id = sp.project_id WHERE sp.storage = 'file' AND sp.status NOT IN ('superseded','archived')"
	var args []any
	switch {
	case project != nil:
		q += " AND sp.project_id = ?"
		args = append(args, project.Int("id"))
	case !allContexts:
		q += " AND p.context_id = ?"
		args = append(args, s.contextOrDefault(context).Int("id"))
	}
	out = []*row.Row{}
	for _, sp := range s.q(q+" ORDER BY sp.id", args...) {
		if sp.Str("source_path") == "" || sp.Str("repo_root") == "" {
			continue
		}
		path := filepath.Join(sp.Str("repo_root"), filepath.FromSlash(sp.Str("source_path")))
		if _, e := os.Stat(path); e == nil || !errors.Is(e, fs.ErrNotExist) {
			continue
		}
		out = append(out, row.Of("slug", sp.Str("slug"), "ref", s.specRef(sp), "path", path, "repo_root", sp.Str("repo_root")))
	}
	return out, nil
}

// nearestDir is the closest existing ancestor directory of dir.
func nearestDir(dir string) string {
	for d := dir; ; d = filepath.Dir(d) {
		if fi, err := os.Stat(d); err == nil && fi.IsDir() {
			return d
		}
		if filepath.Dir(d) == d {
			return d
		}
	}
}

// relBelow is path relative to its ancestor base.
func relBelow(base, path string) string {
	r, err := filepath.Rel(base, path)
	if err != nil {
		return path
	}
	return r
}
