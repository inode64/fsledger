package mirror_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/mirror"
	"github.com/inode64/fsledger/internal/resource"
)

// One entry that cannot be inspected fails the whole operation, so the alert has to say which one it is.
func TestMirrorNamesTheSourceItCannotInspect(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("permission denial requires an unprivileged user")
	}

	source := t.TempDir()
	directory := filepath.Join(source, "directory")
	path := filepath.Join(directory, "file")
	writeFiles(t, path)

	info, err := os.Stat(directory)
	must(t, err)

	matcher, err := exclude.New()
	must(t, err)

	syncer, err := mirror.Open(t.TempDir(), []string{source}, matcher, "sha256")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(syncer) })

	// A directory that can be listed but not searched.
	must(t, os.Chmod(directory, 0o600))
	t.Cleanup(func() { must(t, os.Chmod(directory, info.Mode())) })

	for name, err := range map[string]error{
		"reconciliation": syncer.ReconcileContext(t.Context()),
		"event":          syncer.ApplyPaths(t.Context(), []string{path}),
	} {
		if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), path) {
			t.Errorf("%s does not name %s: %v", name, path, err)
		}
	}
}
