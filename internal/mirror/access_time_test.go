package mirror_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/mirror"
	"github.com/inode64/fsledger/internal/resource"
)

// The daemon's own read is no use of the file: the catalog shows the access time, and others expire files by it.
func TestCopyKeepsSourceAccessTime(t *testing.T) {
	t.Parallel()

	source := t.TempDir()
	path := filepath.Join(source, "file")
	writeFiles(t, path)

	accessed := time.Now().Add(-48 * time.Hour)
	must(t, os.Chtimes(path, accessed, time.Time{}))

	matcher, err := exclude.New()
	must(t, err)

	syncer, err := mirror.Open(t.TempDir(), []string{source}, matcher, "sha256")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(syncer) })
	must(t, syncer.ReconcileContext(t.Context()))

	var stat unix.Stat_t
	must(t, unix.Stat(path, &stat))

	if kept := time.Unix(stat.Atim.Unix()); !kept.Equal(accessed) {
		t.Fatalf("copying moved the access time from %v to %v", accessed, kept)
	}
}
