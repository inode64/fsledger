package daemon

import (
	"testing"

	"github.com/inode64/fsledger/internal/exclude"
)

// A shared Audit key accepts a path that some repository using it watches without excluding it, at a component
// boundary, and follows the roots each repository publishes later.
func TestAuditScopesAcceptWatchedPathsOnly(t *testing.T) {
	t.Parallel()

	web, err := exclude.New("/srv/web/cache/**")
	if err != nil {
		t.Fatal(err)
	}

	plain, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	webRoots := newActiveRoots([]string{"/srv/web"})
	accept := acceptsAuditScopes([]auditScope{
		{matcher: web, roots: webRoots},
		{matcher: plain, roots: newActiveRoots([]string{"/etc"})},
	})

	for path, accepted := range map[string]bool{
		"/srv/web/index.php":  true,
		"/srv/web/cache/page": false,
		"/etc/passwd":         true,
		"/srv/webapp/index":   false,
		"/var/log/messages":   false,
	} {
		if accept(path) != accepted {
			t.Errorf("%s: accepted %t, want %t", path, !accepted, accepted)
		}
	}

	webRoots.store([]string{"/srv/web", "/opt/app"})

	if !accept("/opt/app/config") {
		t.Fatal("a root published after start was not accepted")
	}

	// Another repository sharing the key may watch what this one excludes.
	shared := acceptsAuditScopes([]auditScope{
		{matcher: web, roots: webRoots},
		{matcher: plain, roots: newActiveRoots([]string{"/srv/web/cache"})},
	})
	if !shared("/srv/web/cache/page") {
		t.Fatal("a path one repository excludes and another watches was refused")
	}
}
