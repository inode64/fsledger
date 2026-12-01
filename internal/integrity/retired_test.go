package integrity_test

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/mountinfo"
)

// A recorded nested point is retired, and so forgotten instead of waited for, only when nothing is mounted there
// and its directory is gone too: never one holding a root, inside another unmounted recorded point, which took
// its directory along, or on a remote filesystem, which may show it again.
func TestRetiredOnlyForgetsNestedPointsWhoseDirectoryIsGone(t *testing.T) {
	t.Parallel()

	base := t.TempDir()
	root := filepath.Join(base, "source")
	present := filepath.Join(root, "present")
	gone, outer := filepath.Join(root, "gone"), filepath.Join(root, "outer")
	inner, mounted := filepath.Join(outer, "inner"), filepath.Join(root, "mounted")
	share := filepath.Join(root, "share")
	remote := filepath.Join(share, "volume")

	err := os.MkdirAll(present, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	table, err := mountinfo.Parse(strings.NewReader(fmt.Sprintf(`1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / %s rw - ext4 /dev/sdb1 rw
3 1 0:40 / %s rw - nfs4 server:/share rw
`, mounted, share)))
	if err != nil {
		t.Fatal(err)
	}

	recorded := []string{gone, present, outer, inner, mounted, remote}

	for point, retired := range map[string]bool{
		gone:    true,
		outer:   true,
		present: false,
		inner:   false,
		mounted: false,
		remote:  false,
	} {
		if integrity.Retired(point, []string{root}, recorded, table) != retired {
			t.Errorf("%s: retired %t, want %t", point, !retired, retired)
		}
	}

	lost := filepath.Join(base, "lost")
	if integrity.Retired(lost, []string{lost}, []string{lost}, table) {
		t.Fatal("a point holding a root was retired although its directory is gone")
	}
}
