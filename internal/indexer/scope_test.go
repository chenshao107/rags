package indexer

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/chenshao/rags/internal/config"
)

func TestScopedUpdateBoundaries(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"docs/A/sub", "docs/AB", "docs/.git", "other"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "other"), filepath.Join(root, "docs/link")); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultProjectConfig("test")
	cfg.Paths = []string{"docs"}
	for _, bad := range []string{"", ".", "../other", root, "docs/link", "docs/.git", "other", "docs/missing"} {
		if _, _, err := LimitScan(root, cfg, []string{bad}); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	scan, scope, err := LimitScan(root, cfg, []string{"docs/A/sub", "docs/A/", "docs/A"})
	if err != nil || !slices.Equal(scan.Paths, []string{"docs/A"}) {
		t.Fatalf("paths=%v err=%v", scan.Paths, err)
	}
	state := config.ProjectState{Files: map[string]string{"docs/A/a": "current", "docs/A/b": "ok", "docs/AB/c": "keep"}}
	indexed := map[string]string{"docs/A/a": "", "docs/A/b": "ok", "docs/A/deleted": "old", "docs/AB/orphan": "keep"}
	files := []FileInfo{{RelPath: "docs/A/a", Hash: "current"}, {RelPath: "docs/A/b", Hash: "ok"}}
	subset := scope.DiffState(state, indexed, files)
	added, modified, skipped, deleted := ComputeDiff(files, subset)
	if len(added) != 0 || len(modified) != 1 || modified[0].RelPath != "docs/A/a" || !modified[0].PreviouslyIndexed || len(skipped) != 1 || !slices.Equal(deleted, []string{"docs/A/deleted"}) {
		t.Fatalf("added=%v modified=%v skipped=%v deleted=%v", added, modified, skipped, deleted)
	}
	if state.Files["docs/AB/c"] != "keep" {
		t.Fatal("modified unrelated state")
	}
}
