package exclude_test

import (
	"math/rand/v2"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bmatcuk/doublestar/v4"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/pathutil"
)

// realistic resembles a host-wide exclusion list: mostly suffix and name rules.
func realistic() []string {
	return []string{
		"**/*.bak", "**/*.bak*", "**/*.old*", "**/*-$", "**/*~", "**/#*#", "**/.#*", "**/old", "**/*.log",
		"**/etc/cups/certs", "**/etc/adjtime", "**/.idea/**", "**/__pycache__/**", `**/\{arch\}`,
		"**/=RELEASE-ID", "**/root/.ssh/known_hosts*", "/var/lib/dhcp/*.leases*", "/etc/ha/deps*/**",
		"/etc/*.backup.upd-*/**", "/etc/*.copia*/**", "/etc/ssh/moduli", "/var/lib/app/locales/**",
		"/srv/site/**/cache/**", "**/tmpdir*/**", "etc/relative", "etc/rel*/**",
	}
}

// edges are checked one at a time so that a pattern matching everything cannot hide the others.
func edges() []string {
	return []string{
		"**", "/**", "**/*", "/*", "/", "*", "a", "a/**", "/a", "/a/**", "**/a*", "**/*a", "**/a*b*c", "**/*a*",
		"**/a*a", "**/ab*ba", "/etc/*", "/etc/x*/**", "/a/b*/**", "**/a/b", "**/a/b/**", "**/[ab]", "**/{a,b}",
		"{/a,**/b}/**", "{*,srv/*}/etc/**", "{,/a}/b/**", `{/a\,b,[,}]x,{/c,d*}}/a`,
		"/e?c/**", "**/a/**/b", "*/a", "/*/a", `**/e\?c`, "**/*/a", "**/a/*",
		"**/a/", "/a/", "a/", "**/a/b/", "/a*", "/*a*/b", "**/*.[ch]", `**/\*x`, "**/a b", "/a b/**",
		"**/a/b*", "/a/**/b*", "**/.a", "**/a.b*c", "/**/a", "**/**/a", "**/a*/**", "/a*/**", "a*",
		// "/**" may match nothing, the slash before it included.
		"/a/**/", "/a/**/**", "/etc/**/", "**/a/**/", "a/**/", "/a//**", "/a/**/b/",
		"//", "//a", "/a//b/", "**//a", "**/a//", "a//b", "/a*//", "/a/b*/",
		// A wildcard bounded by character classes, which the compiled rules leave to doublestar.
		"**/t-*-[0-9][0-9]",
	}
}

func components() []string {
	return []string{
		"a", "b", "aa", "ab", "ba", "abba", "abc", "aXbYc", "c", "etc", "x", "xa", "cups", "certs", "old", "older",
		"deps", "deps.old", "dep", ".idea", "f.bak", "f.bak1", ".bak", "a.old.b", "#x#", ".#x", "x~", "x-$",
		"known_hosts", "known_hosts.old", "{arch}", "=RELEASE-ID", "var", "lib", "dhcp", "d.leases", "leases",
		"sermo.backup.upd-1", "ha", "srv", "site", "cache", "tmpdir", "tmpdir2", "root", ".ssh", "ssh",
		"moduli", "relative", "rel1", "app", "locales", "e?c", "[ab]", "f.log", "adjtime",
		"a b", "*x", "f.c", "f.h", ".a", "a.bXc", "a.bc", "b1", "t-a-12", "t-a-1", "t-a-12.x", "t--12", "t-12",
	}
}

// reference is the previous Matcher algorithm: every pattern through doublestar on every ancestor. It keeps
// the answer of each ancestor, which many sample paths share.
type reference struct {
	known    map[string]bool
	patterns []string
}

func (expected reference) match(path string) bool {
	path = filepath.Clean(path)

	return pathutil.HasGitComponent(path) || expected.matchAncestors(path)
}

func (expected reference) matchAncestors(candidate string) bool {
	if candidate == "." {
		return false
	}

	matched, found := expected.known[candidate]
	if !found {
		matched = referenceCandidate(expected.patterns, candidate) ||
			(candidate != "/" && expected.matchAncestors(filepath.Dir(candidate)))
		expected.known[candidate] = matched
	}

	return matched
}

func referencePattern(pattern, target string) bool {
	directory, found := strings.CutSuffix(pattern, "/**")

	return doublestar.MatchUnvalidated(pattern, target) || found && doublestar.MatchUnvalidated(directory, target)
}

func referenceCandidate(patterns []string, candidate string) bool {
	for _, pattern := range patterns {
		target := candidate
		if !strings.HasPrefix(pattern, "/") {
			target = strings.TrimPrefix(candidate, "/")
		}

		absolute := func(form string) bool { return referencePattern(form, candidate) }
		if referencePattern(pattern, target) || slices.ContainsFunc(absoluteAlternatives(pattern), absolute) {
			return true
		}
	}

	return false
}

// absoluteAlternatives writes out the absolute patterns that the leading braces of some edges stand for.
func absoluteAlternatives(pattern string) []string {
	return map[string][]string{
		"{/a,**/b}/**":            {"/a/**"},
		"{,/a}/b/**":              {"/b/**", "/a/b/**"},
		`{/a\,b,[,}]x,{/c,d*}}/a`: {`/a\,b/a`, "/c/a"},
	}[pattern]
}

func samplePaths() []string {
	pool := components()
	paths := make([]string, 0, len(pool)*(len(pool)+1)+20000+32)
	paths = append(paths, "/", ".", "etc", "etc/relative", "etc/rel1/x", "a/b", "a")

	for _, first := range pool {
		paths = append(paths, "/"+first)
		for _, second := range pool {
			paths = append(paths, "/"+first+"/"+second)
		}
	}

	random := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // Reproducible test input, not security.
	for range 20000 {
		parts := make([]string, 3+random.IntN(4))
		for index := range parts {
			parts[index] = pool[random.IntN(len(pool))]
		}

		paths = append(paths, "/"+strings.Join(parts, "/"))
	}

	return append(
		paths,
		"/srv/site/a/b/cache/f",
		"/srv/site/cache",
		"/etc/ha/deps",
		"/etc/ha/deps.old/x",
		"/var/lib/dhcp/d.leases",
		"/var/lib/app/locales/x",
		"/root/.ssh/known_hosts.old",
		"/x/etc/cups/certs/a",
		"/etc/application.backup.upd-1/a",
	)
}

func TestCompiledRulesMatchDoublestar(t *testing.T) {
	t.Parallel()

	single := edges()
	sets := make([][]string, 0, len(single)+1)

	sets = append(sets, realistic())
	for _, pattern := range single {
		sets = append(sets, []string{pattern})
	}

	paths := samplePaths()
	// Every set updates the same coverage counters, which under the race detector takes longer the more sets run at once.
	turns := make(chan struct{}, 4)

	for _, patterns := range sets {
		t.Run(strings.Join(patterns, " "), func(t *testing.T) {
			t.Parallel()

			turns <- struct{}{}

			defer func() { <-turns }()

			compareWithDoublestar(t, patterns, paths)
		})
	}
}

func compareWithDoublestar(t *testing.T, patterns, paths []string) {
	t.Helper()

	matcher, err := exclude.New(patterns...)
	if err != nil {
		t.Fatal(patterns, err)
	}

	// New drops empty components as filepath.Clean does; these patterns have no dot components to resolve.
	cleaned := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		cleaned = append(cleaned, filepath.Clean(pattern))
	}

	expected := reference{known: make(map[string]bool, len(paths)), patterns: cleaned}

	for _, path := range paths {
		want := expected.match(path)
		if matcher.Match(path) != want {
			t.Errorf("%q on %q: Match=%v, doublestar=%v", patterns, path, !want, want)
		}

		// Walkers call MatchEntry only below a directory that was not excluded.
		parent := filepath.Dir(filepath.Clean(path))
		if parent != path && !expected.match(parent) && matcher.MatchEntry(path) != want {
			t.Errorf("%q on %q: MatchEntry=%v, doublestar=%v", patterns, path, !want, want)
		}
	}
}

func BenchmarkMatch(b *testing.B) {
	patterns := realistic()
	for index := range 80 {
		patterns = append(patterns, "/etc/service"+strings.Repeat("x", index%7)+"/generated*/**")
	}

	matcher, err := exclude.New(patterns...)
	if err != nil {
		b.Fatal(err)
	}

	paths := []string{"/etc/nginx/sites-enabled/default.conf", "/var/www/site/htdocs/wp-config.php", "/etc/a.bak"}

	b.Run("doublestar", func(b *testing.B) {
		for index := range b.N {
			reference{known: make(map[string]bool), patterns: patterns}.match(paths[index%len(paths)])
		}
	})

	b.Run("Match", func(b *testing.B) {
		for index := range b.N {
			matcher.Match(paths[index%len(paths)])
		}
	})

	b.Run("MatchEntry", func(b *testing.B) {
		for index := range b.N {
			matcher.MatchEntry(paths[index%len(paths)])
		}
	})
}
