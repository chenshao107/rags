package project

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/chenshao/rags/internal/config"
)

// LockUpdate locks the .rags directory inode, shared with bind-mounted hosts.
// Closing the returned descriptor (including on process exit) releases it.
func LockUpdate(root string) (*os.File, error) {
	dir, err := os.Open(filepath.Join(root, config.RagsDir))
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		dir.Close()
		if err == syscall.EWOULDBLOCK {
			return nil, fmt.Errorf("an update is already running in %s", root)
		}
		return nil, fmt.Errorf("lock update: %w", err)
	}
	return dir, nil
}

//go:embed update-hooks.sh
var hookRunner string

func RunUpdateHooks(root, dir string) ([]string, error) {
	if dir == "" {
		return nil, nil
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("invalid hook directory: %s", dir)
	}
	file, err := os.CreateTemp("", "rags-scopes-*")
	if err != nil {
		return nil, err
	}
	defer os.Remove(file.Name())
	if err := file.Close(); err != nil {
		return nil, err
	}
	cmd := exec.Command("sh", "-c", hookRunner, "update-hooks", dir, file.Name())
	cmd.Dir = root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("update hook failed: %w", err)
	}
	data, err := os.ReadFile(file.Name())
	if err != nil {
		return nil, err
	}
	var scopes []string
	for _, line := range strings.Split(string(data), "\n") {
		if line != "" {
			scopes = append(scopes, line)
		}
	}
	return scopes, nil
}
