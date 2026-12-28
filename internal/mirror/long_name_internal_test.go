package mirror

import (
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/resource"
)

// exFAT, NTFS and CIFS limit a name to 255 UTF-16 units, up to 765 bytes, and most filesystems that hold a mirror to
// 255 bytes. One such name must not keep every other change from being committed. The source here refuses it too,
// with the error of the mirror.
func TestNamesTooLongForTheMirrorAreLeftOut(t *testing.T) {
	t.Parallel()

	source := t.TempDir()

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	syncer, err := Open(t.TempDir(), []string{source}, matcher, "sha256")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { resource.Close(syncer) })

	long := filepath.Join(source, strings.Repeat("n", unix.NAME_MAX+1))

	for name, path := range map[string]string{"name": long, "parent": filepath.Join(long, "below")} {
		err = syncer.ApplyPaths(t.Context(), []string{path})
		if err != nil {
			t.Errorf("event with a long %s: %v", name, err)
		}

		seen := make(map[string]bool)

		err = syncer.copySeen(t.Context(), path, copyCached, seen)
		if err != nil || len(seen) != 0 {
			t.Errorf("walk with a long %s: %d seen, %v", name, len(seen), err)
		}
	}
}
