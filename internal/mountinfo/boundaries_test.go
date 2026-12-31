package mountinfo_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/mountinfo"
)

// boundaryRoot is the source the boundary tests split.
const boundaryRoot = "/srv"

// A root splits into one boundary per filesystem it spans, each walked with the mount points below it left to
// their own boundaries; an excluded mount point gets none.
func TestBoundariesSplitRootsAtMountPoints(t *testing.T) {
	t.Parallel()

	const data, volume, cache = "/srv/data", "/srv/data/vol", "/srv/data/cache"

	mounts, err := mountinfo.Parse(strings.NewReader(`1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 8:2 / /srv/data rw - xfs /dev/sdb1 rw
3 2 8:3 / /srv/data/vol rw - ext4 /dev/sdc1 rw
4 2 0:30 / /srv/data/cache rw - tmpfs none rw
`))
	if err != nil {
		t.Fatal(err)
	}

	boundaries := mountinfo.Boundaries(boundaryRoot, mounts, func(path string) bool { return path == cache })

	want := []mountinfo.Boundary{
		{Path: boundaryRoot, Nested: []string{data, cache, volume}, Mount: mounts[0]},
		{Path: data, Nested: []string{cache, volume}, Mount: mounts[1]},
		{Path: volume, Nested: nil, Mount: mounts[2]},
	}
	if !slices.EqualFunc(boundaries, want, func(got, expected mountinfo.Boundary) bool {
		return got.Path == expected.Path && slices.Equal(got.Nested, expected.Nested) && got.Mount == expected.Mount
	}) {
		t.Fatalf("boundaries %+v, want %+v", boundaries, want)
	}

	if excluded := mountinfo.Boundaries(boundaryRoot, mounts, func(string) bool { return true }); len(excluded) != 0 {
		t.Fatal("an excluded root kept boundaries", excluded)
	}
}

// An automount point holds the automounter's entry and the filesystem mounted over it: one boundary, the visible one.
func TestBoundariesSkipCoveredMounts(t *testing.T) {
	t.Parallel()

	mounts, err := mountinfo.Parse(strings.NewReader(`1 0 8:1 / / rw - ext4 /dev/sda1 rw
2 1 0:50 / /srv/data rw - autofs systemd-1 rw
3 2 8:2 / /srv/data rw - ext4 /dev/sdb1 rw
`))
	if err != nil {
		t.Fatal(err)
	}

	boundaries := mountinfo.Boundaries(boundaryRoot, mounts, func(string) bool { return false })
	if len(boundaries) != 2 || boundaries[1].Mount != mounts[2] {
		t.Fatalf("boundaries %+v", boundaries)
	}
}

// Without a mount table a root is still watched, as one boundary of unknown type.
func TestBoundariesOfARootInNoMountTable(t *testing.T) {
	t.Parallel()

	boundaries := mountinfo.Boundaries(boundaryRoot, nil, func(string) bool { return false })
	if len(boundaries) != 1 || boundaries[0].Path != boundaryRoot || boundaries[0].Nested != nil ||
		boundaries[0].Mount.Point != boundaryRoot || boundaries[0].Mount.Type != event.Unknown {
		t.Fatalf("boundaries %+v", boundaries)
	}
}

func TestResolveUsesVisibleBaseRegardlessOfMountOrder(t *testing.T) {
	t.Parallel()

	mounts := []mountinfo.Mount{
		{ID: 3, Parent: 2, Point: boundaryRoot, Type: "nfs"},
		{ID: 1, Point: "/", Type: "ext4"},
		{ID: 2, Parent: 1, Point: boundaryRoot, Type: "autofs"},
	}
	for _, root := range []string{boundaryRoot, boundaryRoot + "/child"} {
		boundaries := mountinfo.Boundaries(root, mounts, func(string) bool { return false })
		if len(boundaries) != 1 || boundaries[0].Mount != mounts[0] || !mountinfo.OnRemote(root, mounts) {
			t.Fatal("covered base selected", boundaries)
		}
	}
}
