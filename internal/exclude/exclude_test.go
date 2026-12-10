package exclude_test

import (
	"testing"

	"github.com/inode64/fsledger/internal/exclude"
)

func TestMatchCoversDirectoriesAncestorsAndProtectedTrees(t *testing.T) {
	t.Parallel()

	matcher, err := exclude.New(
		"/srv/site/**/cache/**", "**/*.log", "/etc/*.backup.upd-*/**", "**/old", "/etc/ha/deps*/**", "**/tmpdir*/**",
	)
	if err != nil {
		t.Fatal(err)
	}

	matcher = matcher.Protect("/var/lib/state[1]")

	for path, excluded := range map[string]bool{
		"/srv/site/cache":                        true, // the directory itself, not only its contents
		"/srv/site/a/b/cache/file.php":           true,
		"/srv/site/cached/file.php":              false,
		"/srv/site/a/debug.log":                  true,
		"/etc/application.backup.upd-1":          true,
		"/etc/application.backup.upd-1/services": true,
		"/etc/application.conf":                  false,
		"/home/user/old/deep/file":               true, // an excluded ancestor excludes everything below
		// A trailing wildcard that matches nothing more must still exclude the directory itself:
		// doublestar alone does not match "deps*/**" against "deps".
		"/etc/ha/deps":              true,
		"/etc/ha/deps.old/x":        true,
		"/srv/tmpdir":               true,
		"/etc/ha/dep":               false,
		"/home/user/older":          false,
		"/var/lib/state[1]/catalog": true, // protected trees are literal, not patterns
		"/var/lib/state1/catalog":   false,
		"/srv/repo/.git/config":     true,
		// fsledger's own temporaries, possibly left by a crash, but only under their exact prefixes.
		"/srv/site/.fsledger-inbound-ID-0":     true,
		"/srv/site/.fsledger-restore-ABC":      true,
		"/srv/site/.fsledger-restore-ABC/file": true,
		"/srv/site/.fsledger-restored":         false,
		"/srv/site/.FSLEDGER-RESTORE-ABC":      false,
	} {
		if matcher.Match(path) != excluded {
			t.Errorf("%s: excluded=%v, want %v", path, !excluded, excluded)
		}
	}

	_, err = exclude.New("/etc/[a")
	if err == nil {
		t.Fatal("invalid pattern accepted")
	}
}

// Character classes after a wildcard let a pattern exclude a churning temporary name without also hiding
// a script dropped under a similar name, which a bare trailing wildcard would.
func TestMatchCharacterClassesBoundTheWildcard(t *testing.T) {
	t.Parallel()

	matcher, err := exclude.New(
		"**/wp-content/temp-write-test-*-[0-9][0-9][0-9][0-9][0-9][0-9][0-9][0-9]",
		"**/wp-content/duplicator-backups/building_lock_*.txt",
	)
	if err != nil {
		t.Fatal(err)
	}

	for path, excluded := range map[string]bool{
		"/srv/site/wp-content/temp-write-test-6b1ab9156e64b7-59549668":         true,
		"/srv/site/wp-content/temp-write-test-6b1ab9156e64b7-59549668.php":     false,
		"/srv/site/wp-content/temp-write-test-x.php":                           false,
		"/srv/site/wp-content/temp-write-test-1-12345678.php5":                 false,
		"/srv/site/wp-content/temp-write-test-1-1234567":                       false,
		"/srv/site/wp-content/plugins/temp-write-test-6b1ab9156e64b7-59549668": false,
		"/srv/site/wp-content/duplicator-backups/building_lock_20506b7c.txt":   true,
		"/srv/site/wp-content/duplicator-backups/building_lock_x.php":          false,
		"/srv/site/wp-content/duplicator-backups/index.php":                    false,
		"/srv/site/wp-content/duplicator-backups":                              false,
	} {
		if matcher.Match(path) != excluded {
			t.Errorf("%s: excluded=%v, want %v", path, !excluded, excluded)
		}
	}
}
