package mountinfo_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/mountinfo"
)

func TestParsingAndNestedMounts(t *testing.T) {
	t.Parallel()

	data := `1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 0:22 / /srv/archive rw - nfs4 host:/archive rw
3 1 0:23 / /srv/with\040space rw - fuse.sshfs remote rw,user_id=1000,group_id=1000
`

	mounts, err := mountinfo.Parse(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}

	resolved := mountinfo.Resolve("/srv", mounts)
	if len(resolved) != 3 || resolved[0].Point != "/" || resolved[2].Point != "/srv/with space" ||
		!resolved[1].Remote() || resolved[2].UserID != "1000" || resolved[1].UserID != "" {
		t.Fatalf("wrong mounts: %+v", resolved)
	}

	_, parseErr := mountinfo.Parse(strings.NewReader("malformed"))
	if parseErr == nil {
		t.Fatal("invalid mountinfo accepted")
	}
}

// The kernel keeps listing a filesystem that a later mount hides by covering a directory above its mount point.
// No path leads to it, nor to what is mounted on it, so it must not pass for the filesystem of that path.
func TestParsingLeavesOutHiddenMounts(t *testing.T) {
	t.Parallel()

	mounts, err := mountinfo.Parse(strings.NewReader(`1 1 0:2 / / rw - rootfs none rw
2 1 8:1 / /srv/data/volume rw - ext4 /dev/sda1 rw
3 2 8:2 / /srv/data/volume/deep rw - ext4 /dev/sdb1 rw
4 1 8:3 / /srv/data rw - ext4 /dev/sdc1 rw
5 4 8:4 / /srv/data/other rw - ext4 /dev/sdd1 rw
6 1 0:50 / /srv/automount rw - autofs systemd-1 rw
7 6 8:5 / /srv/automount rw - ext4 /dev/sde1 rw
`))
	if err != nil {
		t.Fatal(err)
	}

	identifiers := make([]int, 0, len(mounts))
	for _, mount := range mounts {
		identifiers = append(identifiers, mount.ID)
	}

	if want := []int{1, 4, 5, 6, 7}; !slices.Equal(identifiers, want) {
		t.Fatalf("mounts %v, want %v", identifiers, want)
	}
}
