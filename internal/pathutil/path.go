// Package pathutil shares lexical path predicates without filesystem access.
package pathutil

import (
	"cmp"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

// ValidAbsolute accepts canonical absolute paths without NUL bytes.
func ValidAbsolute(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsRune(path, 0)
}

// ValidRelative accepts canonical local entry paths without NUL bytes or the root itself.
func ValidRelative(path string) bool {
	return filepath.IsLocal(path) && filepath.Clean(path) == path && path != "." && !strings.ContainsRune(path, 0)
}

// HasGitComponent reserves Git metadata case-insensitively at every depth.
func HasGitComponent(path string) bool {
	return anyComponent(path, func(part string) bool { return strings.EqualFold(part, ".git") })
}

// Temporary prefixes begin the names inbound synchronization and restore stage beside their
// destinations, which may lie inside a watched source.
const (
	InboundTemporaryPrefix = ".fsledger-inbound-"
	RestoreTemporaryPrefix = ".fsledger-restore-"
)

// HasTemporaryComponent reserves fsledger's own temporaries at every depth, so one left by a crash
// or observed mid-operation is never recorded as a source entry. Unlike .git, case is significant.
func HasTemporaryComponent(path string) bool {
	return anyComponent(path, func(part string) bool {
		return strings.HasPrefix(part, InboundTemporaryPrefix) || strings.HasPrefix(part, RestoreTemporaryPrefix)
	})
}

// anyComponent reports a component of path that match accepts.
func anyComponent(path string, match func(string) bool) bool {
	for part := range strings.SplitSeq(path, "/") {
		if match(part) {
			return true
		}
	}

	return false
}

// Contains compares components of already canonical paths, not textual prefixes. An empty
// parent, such as an unset optional path, contains nothing.
func Contains(parent, child string) bool {
	if parent == "" || parent == child {
		return parent != ""
	}

	parent = strings.TrimSuffix(parent, "/")

	return len(child) > len(parent) && child[len(parent)] == '/' && strings.HasPrefix(child, parent)
}

// Within reports whether a canonical path belongs to any configured root.
func Within(roots []string, path string) bool {
	return slices.ContainsFunc(roots, func(root string) bool { return Contains(root, path) })
}

// Parent returns the directory of a canonical path without cleaning it again.
func Parent(path string) string {
	parent, _, found := strings.CutLast(path, "/")
	if !found {
		return "."
	}

	return cmp.Or(parent, "/")
}

// HasAncestor reports whether a strict ancestor of path is in roots.
func HasAncestor(roots map[string]struct{}, path string) bool {
	if len(roots) == 0 {
		return false
	}

	for path != "/" && path != "." {
		path = Parent(path)
		if _, found := roots[path]; found {
			return true
		}
	}

	return false
}

// CompactRoots sorts canonical roots and removes duplicates and roots covered by an ancestor.
func CompactRoots(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}

	selected := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		selected[path] = struct{}{}
	}

	return slices.DeleteFunc(slices.Sorted(maps.Keys(selected)), func(path string) bool {
		return HasAncestor(selected, path)
	})
}
