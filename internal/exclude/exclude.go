// Package exclude implements the project's recursive glob policy.
package exclude

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/inode64/fsledger/internal/pathutil"

	"github.com/inode64/fsledger/internal/fault"

	"github.com/bmatcuk/doublestar/v4"
)

// Matcher combines global and repository-specific exclusions.
type Matcher struct {
	rules     *rules
	protected []string
}

// New validates all patterns before they can be used.
func New(patterns ...string) (*Matcher, error) {
	normalized := make([]string, 0, len(patterns))

	for _, pattern := range patterns {
		clean, _, err := normalize(pattern)
		if err != nil {
			return nil, err
		}

		normalized = append(normalized, clean)
	}

	return &Matcher{rules: compile(normalized, true), protected: nil}, nil
}

// normalize collapses empty components and reports an unescaped trailing slash.
// Only selections need that distinction, since exclusions already check ancestors.
func normalize(pattern string) (string, bool, error) {
	invalid := fmt.Sprintf("invalid exclusion %q", pattern)
	parts := components(pattern)
	directory := len(parts) > 1 && parts[len(parts)-1] == ""
	kept := parts[:0]

	for _, component := range parts {
		if component == "." || component == ".." {
			return "", false, fault.New(invalid + `: "." and ".." components never match; write the clean path`)
		}

		if component != "" {
			kept = append(kept, component)
		}
	}

	clean := strings.Join(kept, "/")
	if strings.HasPrefix(pattern, "/") {
		clean = "/" + clean
	}

	if clean == "" || !doublestar.ValidatePattern(clean) {
		return "", false, fault.New(invalid)
	}

	return clean, directory, nil
}

// Selection normalizes an allowlist pattern as New does, for doublestar to match
// complete paths. An allowlist has no ancestor rule, so a matching directory's
// contents stay unselected unless a trailing slash names the directory: it then
// becomes "dir/**", the directory and everything below it.
func Selection(pattern string) (string, error) {
	clean, directory, err := normalize(pattern)
	if err != nil {
		return "", err
	}

	if directory {
		clean = strings.TrimSuffix(clean, "/") + "/**"
	}

	return clean, nil
}

// Selector matches complete paths without inheriting exclusions from ancestors.
type Selector struct{ rules *rules }

// NewSelector validates and compiles patterns using Selection's directory semantics.
func NewSelector(patterns ...string) (*Selector, error) {
	normalized := make([]string, len(patterns))
	for index, pattern := range patterns {
		clean, err := Selection(pattern)
		if err != nil {
			return nil, err
		}

		normalized[index] = clean
	}

	return &Selector{rules: compile(normalized, false)}, nil
}

// Match reports whether a pattern selects the path itself.
func (s *Selector) Match(path string) bool {
	matched, _ := s.rules.matchAndParent(filepath.Clean(path))

	return matched
}

// components splits at separators. A backslash escapes the next byte, so an
// escaped separator stays inside its component as written.
func components(pattern string) []string {
	parts := make([]string, 0, strings.Count(pattern, "/")+1)

	start, escaped := 0, false

	for index := range len(pattern) {
		switch {
		case escaped:
			escaped = false
		case pattern[index] == '\\':
			escaped = true
		case pattern[index] == '/':
			parts = append(parts, pattern[start:index])
			start = index + 1
		}
	}

	return append(parts, pattern[start:])
}

// Match checks the full absolute path and each ancestor, so excluded directories
// stay excluded during both walking and incremental synchronization.
func (m *Matcher) Match(path string) bool {
	path = filepath.Clean(path)
	if m.reserved(path) {
		return true
	}

	for path != "." {
		matched, parent := m.rules.matchAndParent(path)
		if matched || path == "/" {
			return matched
		}

		path = parent
	}

	return false
}

// MatchEntry checks only path itself. Walkers use it below a root they already
// checked with Match, because they never descend into an excluded directory.
func (m *Matcher) MatchEntry(path string) bool {
	path = filepath.Clean(path)

	if m.reserved(path) {
		return true
	}

	matched, _ := m.rules.matchAndParent(path)

	return matched
}

// Protect adds literal mandatory subtrees; metacharacters in directory names are not globs.
func (m *Matcher) Protect(paths ...string) *Matcher {
	return &Matcher{rules: m.rules, protected: append(append([]string(nil), m.protected...), paths...)}
}

func (m *Matcher) reserved(path string) bool {
	return pathutil.Within(m.protected, path) || pathutil.HasGitComponent(path) || pathutil.HasTemporaryComponent(path)
}
