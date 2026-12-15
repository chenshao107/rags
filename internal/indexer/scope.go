package indexer

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/chenshao/rags/internal/config"
)

// Scope contains disjoint project-relative directory prefixes, including '/'.
// An empty scope represents the entire project.
type Scope []string

func (s Scope) Contains(path string) bool {
	for _, prefix := range s {
		if strings.HasPrefix(path, prefix) {
			return true
		}
	}
	return len(s) == 0
}

// LimitScan intersects requested directories with the configured scan roots.
// Resolving a scope must never cause an update outside its logical path.
func LimitScan(root string, cfg config.ProjectConfig, requested []string) (config.ProjectConfig, Scope, error) {
	if len(requested) == 0 {
		return cfg, nil, nil
	}
	excluded := makeExcludeSet(cfg.Exclude)
	var prefixes []string
	for _, raw := range requested {
		dir := filepath.Clean(raw)
		if !filepath.IsLocal(raw) || dir == "." || strings.ContainsRune(raw, '\n') {
			return cfg, nil, fmt.Errorf("scope must be a project-relative subdirectory: %q", raw)
		}
		path := root
		for _, part := range strings.Split(dir, "/") {
			if excluded[part] {
				return cfg, nil, fmt.Errorf("scope %q is excluded", raw)
			}
			path = filepath.Join(path, part)
			info, err := os.Lstat(path)
			if err != nil {
				return cfg, nil, fmt.Errorf("scope %q: %w", raw, err)
			}
			if !info.IsDir() {
				return cfg, nil, fmt.Errorf("scope must be a directory without symlinks: %q", raw)
			}
		}
		prefixes = append(prefixes, dir+"/")
	}
	sort.Strings(prefixes)
	var scope Scope
	var paths []string
	for _, prefix := range prefixes {
		if len(scope) > 0 && scope.Contains(prefix) {
			continue
		}
		covered := false
		for _, configured := range cfg.Paths {
			base := filepath.Clean(configured)
			if base == "." || strings.HasPrefix(prefix, base+"/") {
				covered = true
				break
			}
		}
		if !covered {
			return cfg, nil, fmt.Errorf("scope %q is outside configured paths", prefix)
		}
		scope = append(scope, prefix)
		paths = append(paths, strings.TrimSuffix(prefix, "/"))
	}
	cfg.Paths = paths
	return cfg, scope, nil
}

// DiffState limits deletion checks to this scan and detects leftover old chunks
// even when the document hash in state.json already matches the current file.
func (s Scope) DiffState(state config.ProjectState, indexed map[string]string, files []FileInfo) config.ProjectState {
	subset := config.ProjectState{Files: make(map[string]string)}
	for path, hash := range state.Files {
		if s.Contains(path) {
			subset.Files[path] = hash
		}
	}
	for path, hash := range indexed {
		if !s.Contains(path) {
			continue
		}
		if previous, ok := subset.Files[path]; !ok || previous != hash {
			// Also include paths missing from state, for orphan cleanup.
			subset.Files[path] = ""
		}
	}
	for i, file := range files {
		_, present := indexed[file.RelPath]
		files[i].PreviouslyIndexed = present
		if !present {
			// Recover if a prior run deleted vectors but failed to save state.
			delete(subset.Files, file.RelPath)
		}
	}
	return subset
}
