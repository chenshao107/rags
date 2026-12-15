package project

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestUpdateLockRelease(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".rags"), 0755); err != nil {
		t.Fatal(err)
	}
	first, err := LockUpdate(root)
	if err != nil {
		t.Fatal(err)
	}
	if second, err := LockUpdate(root); err == nil {
		second.Close()
		t.Fatal("second writer acquired the project lock")
	}
	first.Close()
	next, err := LockUpdate(root)
	if err != nil {
		t.Fatal(err)
	}
	next.Close()
}

func TestOrderedUpdateHooks(t *testing.T) {
	root, hooks := t.TempDir(), t.TempDir()
	write := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(hooks, name), []byte(script), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("10-copy.sh", `test "$PWD" = "$RAGS_ROOT"
echo "docs one" >> "$RAGS_SCOPE_FILE"`)
	write("15-ignored.txt", "exit 1")
	write("20-sync.sh", `echo "资料" >> "$RAGS_SCOPE_FILE"`)
	scopes, err := RunUpdateHooks(root, hooks)
	if err != nil || !slices.Equal(scopes, []string{"docs one", "资料"}) {
		t.Fatalf("scopes=%v err=%v", scopes, err)
	}
	write("00-fail.sh", "exit 7")
	if _, err := RunUpdateHooks(root, hooks); err == nil {
		t.Fatal("hook failure ignored")
	}
}
