package aisummary

import (
	"testing"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
)

// The widest allowlist and no redaction rule: only the names keep the credentials in.
func widestSession(t *testing.T) *Session {
	t.Helper()

	var selection config.Repository

	selection.IACommit = []string{pathProfile}
	selection.IAInclude = []string{"/**"}

	session, err := New(map[string]config.AIProfile{
		pathProfile: testProfile("https://unused.invalid"),
	}).Session(&selection)
	if err != nil {
		t.Fatal(err)
	}

	return session
}

func TestCredentialFilesAreNeverSelected(t *testing.T) {
	t.Parallel()

	session := widestSession(t)

	for path, want := range map[string]bool{
		"/srv/web/.env":                   false,
		"/srv/web/.env.local":             false,
		"/srv/web/.ENV.Production":        false,
		"/srv/web/.env~":                  false,
		"/srv/web/.env-old":               false,
		"/srv/web/..env.swp":              false,
		"/srv/web/prod.env":               false,
		"/srv/web/wp-config.php":          false,
		"/srv/web/WP-Config.php":          false,
		"/srv/web/wp-config.php.bak":      false,
		"/srv/web/.wp-config.php.swp":     false,
		"/srv/web/old-wp-config.txt":      false,
		"/srv/web/index.php":              true,
		"/srv/web/config.environment.php": true,
		"/srv/web/env.php":                true,
		"/srv/.env/lib/module.py":         true,
	} {
		if got := session.selected(path); got != want {
			t.Errorf("%s: selected = %t, want %t", path, got, want)
		}
	}
}

// An endpoint that cannot answer proves that a commit of only these files never reaches the provider.
func TestCommitOfCredentialFilesIsNotSent(t *testing.T) {
	t.Parallel()

	repo, staged := stagedFixture(t)
	versions := map[string]string{
		"/srv/web/.env": staged["/config"], "/srv/web/wp-config.php": staged["/config"],
	}

	text, status := widestSession(t).Summarize(t.Context(), repo, versions)
	if text != "" || status != "no-visible-diff" {
		t.Fatalf("text %q, status %q", text, status)
	}
}

func TestReportLeavesCredentialFilesOut(t *testing.T) {
	t.Parallel()

	var item catalog.ReportItem

	item.Detail.Path = []byte("/srv/web/wp-config.php")

	if input := widestSession(t).reportInput([]catalog.ReportItem{item}); input != "" {
		t.Fatalf("report input %q", input)
	}
}
