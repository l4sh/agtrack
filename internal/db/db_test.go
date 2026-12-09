package db

import (
	"database/sql"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestFreshOpenMigratesToCurrent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	v, _ := d.UserVersion()
	if v != SchemaVersion {
		t.Fatalf("user_version %d", v)
	}
	var fk, bt int
	var jm string
	d.QueryRow("PRAGMA foreign_keys").Scan(&fk)
	d.QueryRow("PRAGMA busy_timeout").Scan(&bt)
	d.QueryRow("PRAGMA journal_mode").Scan(&jm)
	if fk != 1 || bt != 5000 || jm != "wal" {
		t.Fatalf("pragmas fk=%d busy=%d jm=%s", fk, bt, jm)
	}
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM pragma_compile_options WHERE compile_options = 'ENABLE_FTS5'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("fts5 missing: %v", err)
	}
}

func TestConcurrentFirstOpenMigratesOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "c.db")
	var wg sync.WaitGroup
	errc := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d, err := Open(path)
			if err != nil {
				errc <- err
				return
			}
			d.Close()
		}()
	}
	wg.Wait()
	close(errc)
	for err := range errc {
		t.Fatal(err)
	}
}

func TestTxRollsBack(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	_ = d.Tx(func() error {
		d.Exec("INSERT INTO meta (key, value) VALUES ('x', '1')")
		return os.ErrInvalid
	})
	var n int
	d.QueryRow("SELECT COUNT(*) FROM meta WHERE key='x'").Scan(&n)
	if n != 0 {
		t.Fatal("not rolled back")
	}
}

func TestSavepointUndoesOnlyItself(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	err = d.Tx(func() error {
		d.Exec("INSERT INTO meta (key, value) VALUES ('a', '1')")
		if d.Savepoint(func() error {
			d.Exec("INSERT INTO meta (key, value) VALUES ('b', '1')")
			return os.ErrInvalid
		}) == nil {
			t.Error("savepoint swallowed the error")
		}
		if !d.InTx() {
			t.Error("outer transaction lost")
		}
		return d.Savepoint(func() error {
			d.Exec("INSERT INTO meta (key, value) VALUES ('c', '1')")
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	var n int
	d.QueryRow("SELECT COUNT(*) FROM meta WHERE key IN ('a','c')").Scan(&n)
	var b int
	d.QueryRow("SELECT COUNT(*) FROM meta WHERE key='b'").Scan(&b)
	if n != 2 || b != 0 {
		t.Fatalf("a,c=%d b=%d", n, b)
	}
}

// AGTRACK_TEST_V2_DB points at a *copy* of a real v2 database.
func TestOpensRealV2Copy(t *testing.T) {
	src := os.Getenv("AGTRACK_TEST_V2_DB")
	if src == "" {
		t.Skip("AGTRACK_TEST_V2_DB not set")
	}
	d, err := Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := os.Stat(src + ".v2.bak"); err != nil {
		t.Fatalf("no pre-migration backup: %v", err)
	}
	var ok string
	d.QueryRow("PRAGMA integrity_check").Scan(&ok)
	if ok != "ok" {
		t.Fatal(ok)
	}
	var missing int
	d.QueryRow("SELECT COUNT(*) FROM events WHERE uid IS NULL").Scan(&missing)
	if missing != 0 {
		t.Fatal("uid backfill incomplete")
	}
}

// v3 -> v4 (agent-features spec "Schema v4"): the v3 file is backed up first,
// rows survive, and the new columns and tables exist.
func TestMigratesV3ToV4WithBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v3.db")
	raw, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append(append([]string{}, schemaV2...), migration3...) {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("%s: %v", firstLine(s), err)
		}
	}
	if _, err := raw.Exec(`INSERT INTO contexts (name, created_at, updated_at) VALUES ('w', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec("PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	raw.Close()

	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, _ := d.UserVersion(); v != SchemaVersion || SchemaVersion != 5 {
		t.Fatalf("version %d, SchemaVersion %d", v, SchemaVersion)
	}
	if _, err := os.Stat(path + ".v3.bak"); err != nil {
		t.Errorf("no v3 backup: %v", err)
	}
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM contexts").Scan(&n); err != nil || n != 1 {
		t.Errorf("contexts after migration: %d (%v)", n, err)
	}
	for _, q := range []string{
		"SELECT session FROM events",
		"SELECT claim_session, claim_last_seen, snoozed_until, snooze_note FROM tasks",
		"SELECT acknowledged_at, acknowledged_by FROM notes",
		"SELECT * FROM task_evidence", "SELECT * FROM checkpoints", "SELECT * FROM actors",
		"SELECT * FROM actor_aliases", "SELECT * FROM rules", "SELECT * FROM rule_events",
		"SELECT * FROM lessons", "SELECT * FROM lesson_triggers", "SELECT * FROM lessons_fts",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}

func TestMigratesV4ToV5WithBackfill(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	raw, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	stmts := append(append(append([]string{}, schemaV2...), migration3...), migration4...)
	for _, s := range stmts {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("%s: %v", firstLine(s), err)
		}
	}
	for _, s := range []string{
		`INSERT INTO contexts (id, name, created_at, updated_at) VALUES (1, 'w', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO projects (id, context_id, name, created_at, updated_at) VALUES (1, 1, 'p', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO tasks (id, project_id, title, created_at, updated_at) VALUES (1, 1, 't', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO artifacts (task_id, kind, value, created_at) VALUES (1, 'branch', 'feat/x', '2026-01-01T00:00:00Z')`,
		`INSERT INTO task_evidence (task_id, kind, value, created_at) VALUES (1, 'commit', 'abc', '2026-01-01T00:00:00Z')`,
		`INSERT INTO specs (id, uid, project_id, slug, created_at, updated_at) VALUES (1, 'u1', 1, 's', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z')`,
		`INSERT INTO spec_versions (id, spec_id, n, sha256, body, parser_version, imported_at) VALUES (1, 1, 1, 'x', '# s', '1', '2026-01-01T00:00:00Z')`,
		`INSERT INTO spec_anchors (id, spec_id, key, pinned_at_version, first_seen_version, last_seen_version, created_at) VALUES (1, 1, 'a', 1, 1, 1, '2026-01-01T00:00:00Z')`,
		`INSERT INTO notes (id, target_type, target_id, body, created_at) VALUES (5, 'spec', 99, 'orphan', '2026-01-01T00:00:00Z')`,
		`INSERT INTO notes (id, target_type, target_id, body, created_at, quote) VALUES (1, 'spec_anchor', 1, 'q', '2026-01-01T00:00:00Z', 'some words')`,
		`INSERT INTO notes (id, target_type, target_id, body, created_at) VALUES (2, 'spec_anchor', 1, 's', '2026-01-01T00:00:00Z')`,
		`INSERT INTO notes (id, target_type, target_id, body, created_at) VALUES (3, 'spec', 1, 'w', '2026-01-01T00:00:00Z')`,
		`INSERT INTO notes (id, target_type, target_id, body, created_at) VALUES (4, 'task', 1, 'n', '2026-01-01T00:00:00Z')`,
		"PRAGMA user_version = 4",
	} {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("%s: %v", s, err)
		}
	}
	raw.Close()

	d, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if v, _ := d.UserVersion(); v != 5 {
		t.Fatalf("version %d", v)
	}
	if _, err := os.Stat(path + ".v4.bak"); err != nil {
		t.Errorf("no v4 backup: %v", err)
	}
	var orphans int
	if err := d.QueryRow("SELECT COUNT(*) FROM notes WHERE id = 5").Scan(&orphans); err != nil || orphans != 0 {
		t.Errorf("orphaned spec note kept: %d (%v)", orphans, err)
	}
	want := map[int]string{1: "quote", 2: "section", 3: "spec", 4: ""}
	for id, scope := range want {
		var got sql.NullString
		if err := d.QueryRow("SELECT scope FROM notes WHERE id = ?", id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got.String != scope {
			t.Errorf("note %d scope %q, want %q", id, got.String, scope)
		}
	}
	var n int
	if err := d.QueryRow("SELECT COUNT(*) FROM artifacts").Scan(&n); err != nil || n != 1 {
		t.Errorf("artifacts kept: %d (%v)", n, err)
	}
	var kind, value string
	if err := d.QueryRow("SELECT kind, value FROM task_evidence WHERE task_id = 1").Scan(&kind, &value); err != nil || kind != "commit" || value != "abc" {
		t.Errorf("evidence lost in the rebuild: %q %q (%v)", kind, value, err)
	}
	if _, err := d.Exec(`INSERT INTO artifacts (task_id, kind, value, created_at) VALUES (1, 'no-pr', 'merged locally', '2026-01-02T00:00:00Z')`); err != nil {
		t.Errorf("no-pr artifact: %v", err)
	}
	if _, err := d.Exec(`INSERT INTO task_evidence (task_id, kind, value, created_at) VALUES (1, 'merged', 'abc', '2026-01-02T00:00:00Z')`); err != nil {
		t.Errorf("merged evidence: %v", err)
	}
	for _, q := range []string{
		"SELECT storage, superseded_by FROM specs",
		"SELECT uncommitted, git_branch FROM spec_versions",
		"SELECT scope, span_anchor_id, said_by, said_quote FROM notes",
		"SELECT said_by FROM events",
	} {
		if _, err := d.Exec(q); err != nil {
			t.Errorf("%s: %v", q, err)
		}
	}
}

// Review: concurrent first opens of a v4 file all succeed and leave one backup.
func TestConcurrentV4OpenersBackUpOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "v4.db")
	raw, err := sql.Open("sqlite", DSN(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range append(append(append([]string{}, schemaV2...), migration3...), migration4...) {
		if _, err := raw.Exec(s); err != nil {
			t.Fatalf("%s: %v", firstLine(s), err)
		}
	}
	if _, err := raw.Exec("PRAGMA user_version = 4"); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	errc := make(chan error, 16)
	for i := 0; i < 16; i++ {
		go func() {
			d, err := Open(path)
			if err == nil {
				d.Close()
			}
			errc <- err
		}()
	}
	for i := 0; i < 16; i++ {
		if err := <-errc; err != nil {
			t.Errorf("open: %v", err)
		}
	}
	if _, err := os.Stat(path + ".v4.bak"); err != nil {
		t.Errorf("no backup: %v", err)
	}
	left, _ := filepath.Glob(path + ".v4.bak.*.tmp")
	if len(left) > 0 {
		t.Errorf("temporary copies left behind: %v", left)
	}
}
