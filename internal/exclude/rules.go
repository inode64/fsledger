package exclude

import (
	"cmp"
	"slices"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
)

// metacharacters are the doublestar syntax; patterns without them are literal.
const metacharacters = `*?[]{}\`

// rules evaluates every pattern against one candidate. Match visits each ancestor,
// so a simple "P/**" contributes only its directory form P: whatever "P/**"
// matches has an ancestor or itself matched by P. Simple shapes are decided with
// string operations; doublestar remains the reference for every other pattern.
type rules struct {
	// names holds "**/name": the last component.
	names map[string]struct{}
	// suffixes holds "/a/b" for "**/a/b": the relative path or a component suffix of it.
	suffixes []string
	// globs holds "**/x*y" split at '*': the last component.
	globs [][]string
	// absolute holds "/a/b": the candidate itself.
	absolute map[string]struct{}
	// children holds "/a/x*y" by parent "/a" (the empty string for "/"): the last component.
	children map[string][][]string
	fallback []fallback
}

type fallback struct {
	pattern, directory, prefix string
	trailing, absolute         bool
}

func compile(patterns []string) *rules {
	result := &rules{
		names: make(map[string]struct{}), suffixes: nil, globs: nil,
		absolute: make(map[string]struct{}), children: make(map[string][][]string), fallback: nil,
	}

	for _, pattern := range slices.Concat(patterns, absoluteForms(patterns)) {
		directory, trailing := strings.CutSuffix(pattern, "/**")
		if !result.add(directory) {
			result.fallback = append(result.fallback, fallback{
				pattern: pattern, directory: directory, trailing: trailing,
				absolute: strings.HasPrefix(pattern, "/"),
				// The directory form is a prefix of the pattern, so its literal prefix bounds both. Trailing
				// slashes are dropped: "/**" may match nothing, the slash before it included.
				prefix: strings.TrimRight(directory[:strings.IndexAny(directory+"*", metacharacters)], "/"),
			})
		}
	}

	return result
}

// absoluteForms expands the leading braces of patterns and returns the absolute results: "{/srv/a,b,}/c" gives
// "/srv/a/c" and "/c". Compared whole with absolute paths, a pattern would match more than it says: the "*" of
// "{*,srv/*}/etc" matches the empty component before the first slash of "/etc".
func absoluteForms(patterns []string) []string {
	var forms []string

	seen := make(map[string]struct{})

	for pending := slices.Clone(patterns); len(pending) > 0; {
		pattern := pending[0]
		pending = pending[1:]

		if !strings.HasPrefix(pattern, "{") {
			continue
		}

		alternatives, rest := leadingBraces(pattern)
		for _, alternative := range alternatives {
			form := alternative + rest
			if _, known := seen[form]; known {
				continue
			}

			seen[form] = struct{}{}

			if strings.HasPrefix(form, "/") {
				forms = append(forms, form)
			}

			pending = append(pending, form)
		}
	}

	return forms
}

// leadingBraces splits the alternatives of the braces that start a validated pattern from what follows them.
func leadingBraces(pattern string) ([]string, string) {
	var alternatives []string

	depth, start, class := 0, 1, false

	for index := 0; index < len(pattern); index++ {
		character := pattern[index]

		switch {
		case character == '\\':
			index++
		case class:
			class = character != ']'
		case character == '[':
			class = true
		case character == '{':
			depth++
		case character == ',' && depth == 1:
			alternatives = append(alternatives, pattern[start:index])
			start = index + 1
		case character == '}':
			depth--
			if depth == 0 {
				return append(alternatives, pattern[start:index]), pattern[index+1:]
			}
		}
	}

	return nil, ""
}

// add records a simple pattern and reports whether it had one of the simple shapes.
func (r *rules) add(pattern string) bool {
	if rest, ok := strings.CutPrefix(pattern, "**/"); ok && rest != "" {
		switch {
		case !strings.ContainsAny(rest, metacharacters) && !strings.Contains(rest, "/"):
			r.names[rest] = struct{}{}
		case !strings.ContainsAny(rest, metacharacters):
			r.suffixes = append(r.suffixes, "/"+rest)
		default:
			parts, simple := componentGlob(rest)
			if !simple {
				return false
			}

			r.globs = append(r.globs, parts)
		}

		return true
	}

	if !strings.HasPrefix(pattern, "/") {
		return false
	}

	if !strings.ContainsAny(pattern, metacharacters) {
		r.absolute[pattern] = struct{}{}

		return true
	}

	parent, name, _ := strings.CutLast(pattern, "/")

	parts, simple := componentGlob(name)
	if strings.ContainsAny(parent, metacharacters) || !simple {
		return false
	}

	r.children[parent] = append(r.children[parent], parts)

	return true
}

// componentGlob splits one path component whose only metacharacter is a single-star
// wildcard. At least one literal part keeps it from matching an empty component.
func componentGlob(name string) ([]string, bool) {
	if strings.Contains(name, "/") || strings.Contains(name, "**") ||
		strings.ContainsAny(name, strings.Trim(metacharacters, "*")) || strings.Trim(name, "*") == "" {
		return nil, false
	}

	return strings.Split(name, "*"), true
}

// The ancestor walk can reuse the split needed for name and child rules.
func (r *rules) matchAndParent(candidate string) (bool, string) {
	parent, name, found := strings.CutLast(candidate, "/")
	if !found {
		parent, name = ".", candidate
	}

	relative, absolute := strings.CutPrefix(candidate, "/")
	matched := r.matchesRelative(relative, name) ||
		absolute && r.matchesAbsolute(candidate, parent, name) ||
		slices.ContainsFunc(r.fallback, func(rule fallback) bool { return rule.matches(candidate, relative) })

	// Root-level child rules use the empty key, but the walk must visit "/".
	return matched, cmp.Or(parent, "/")
}

func (r *rules) matchesRelative(relative, name string) bool {
	_, named := r.names[name]

	return named || slices.ContainsFunc(r.suffixes, func(suffix string) bool {
		return relative == suffix[1:] || strings.HasSuffix(relative, suffix)
	}) || slices.ContainsFunc(r.globs, func(parts []string) bool { return globMatch(parts, name) })
}

func (r *rules) matchesAbsolute(candidate, parent, name string) bool {
	_, named := r.absolute[candidate]

	return named || slices.ContainsFunc(r.children[parent], func(parts []string) bool {
		return globMatch(parts, name)
	})
}

func (rule fallback) matches(candidate, relative string) bool {
	target := relative
	if rule.absolute {
		target = candidate
	}

	// Literal characters before the first metacharacter must match exactly.
	if !strings.HasPrefix(target, rule.prefix) {
		return false
	}

	// compile kept only validated patterns.
	if doublestar.MatchUnvalidated(rule.pattern, target) {
		return true
	}

	// A trailing /** also excludes the directory itself. doublestar does not match it on its own
	// when the last component ends in a wildcard that consumes nothing, as in "deps*/**" and "deps".
	return rule.trailing && doublestar.MatchUnvalidated(rule.directory, target)
}

// globMatch matches a component against parts split at '*'. Taking each middle
// part at its leftmost position is optimal when '*' is the only wildcard.
func globMatch(parts []string, name string) bool {
	last := len(parts) - 1

	rest, ok := strings.CutPrefix(name, parts[0])
	if !ok {
		return false
	}

	for _, part := range parts[1:last] {
		index := strings.Index(rest, part)
		if index < 0 {
			return false
		}

		rest = rest[index+len(part):]
	}

	return strings.HasSuffix(rest, parts[last])
}
