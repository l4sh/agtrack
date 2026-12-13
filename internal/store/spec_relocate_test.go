package store

import (
	"os"
	"path/filepath"
	"testing"
)

// A moved checkout no longer exists, so its symlinks cannot be resolved as a
// whole; the part that still exists is (macOS: /var -> /private/var).
func TestRealAncestorPath(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{
		filepath.Join(link, "gone", "repo"): filepath.Join(real, "gone", "repo"),
		link:                                real,
		filepath.Join(real, "gone"):         filepath.Join(real, "gone"),
		"/nonexistent-agtrack-root/x":       "/nonexistent-agtrack-root/x",
	} {
		if got := realAncestorPath(in); got != want {
			t.Errorf("realAncestorPath(%q) = %q, want %q", in, got, want)
		}
	}
}
