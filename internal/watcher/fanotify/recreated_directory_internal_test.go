package fanotify

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/watcher"
)

// rm -rf conf.d && mkdir -p conf.d/nested may hand the new directories the deleted inode numbers (ext4, xfs).
// The kernel marks died with the old inodes, so the identities remembered for them must not stand for marks.
func TestRecreatedDirectoryWithReusedInodeIsMarkedAgain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	recreated := filepath.Join(root, "conf.d")
	nested := filepath.Join(recreated, "nested")

	err := os.MkdirAll(nested, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name, path, old string
		mask            uint64
		hasOld          bool
	}{
		{"delete", recreated, "", unix.FAN_DELETE, false},
		{"moved from", recreated, "", unix.FAN_MOVED_FROM, false},
		{"rename within the selection", filepath.Join(root, "renamed"), recreated, unix.FAN_RENAME, true},
		{"one-sided rename", recreated, "", unix.FAN_RENAME, true},
	} {
		detector := rememberedTree(t, root, recreated, nested)

		// The current directories carry the remembered identities, exactly as recreated ones reusing the inodes.
		detector.updateDirectoryCoverage(test.path, test.old, unix.FAN_ONDIR|test.mask, test.hasOld)
		assertRecreatedTreeUncovered(t, test.name, detector, root, recreated, nested)

		// A rename also requests marks for the name it reached; only the recreation matters here.
		for len(detector.refreshPaths) != 0 {
			<-detector.refreshPaths
		}

		detector.updateDirectoryCoverage(recreated, "", unix.FAN_ONDIR|unix.FAN_CREATE, false)

		select {
		case path := <-detector.refreshPaths:
			err = detector.markTree(path, nil)
		default:
			t.Fatal(test.name, "recreated directory did not request marks")
		}

		if err == nil {
			t.Fatal(test.name, "recreated directory reused the departed directory's mark")
		}

		assertRecreatedTreeUncovered(t, test.name, detector, root, recreated, nested)
	}
}

// A filesystem unmounted and mounted again brings back the same directory identities, but the kernel destroyed
// their marks: a remount reported below the root must mark them again rather than trust what it remembers.
func TestRemountedDirectoryIsMarkedAgain(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	nested := filepath.Join(root, "nested")

	err := os.Mkdir(nested, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := rememberedTree(t, root, nested)

	detector.Remount(t.TempDir())

	if len(detector.refreshPaths) != 0 || !detector.Covers(filepath.Join(nested, "file")) {
		t.Fatal("a remount outside the root changed its coverage")
	}

	detector.Remount(nested)

	if detector.Covers(filepath.Join(nested, "file")) || !detector.Covers(filepath.Join(root, "file")) {
		t.Fatal("the remounted directory kept its remembered coverage, or its parent lost its own")
	}

	select {
	case path := <-detector.refreshPaths:
		// The rootless watcher fails any fanotify_mark: an error proves that the directory is marked again.
		if path != nested || detector.markTree(path, nil) == nil {
			t.Fatal("the remounted directory was not marked again:", path)
		}
	default:
		t.Fatal("the remounted directory did not request marks")
	}
}

// An unresolved directory deletion or move cannot name the mark to forget. Coverage has to be dropped, or a
// recreated directory that reuses the inode stays unmarked while Covers suppresses its events.
func TestUnresolvedDirectoryDepartureDropsCoverage(t *testing.T) {
	t.Parallel()

	for name, departure := range map[string]uint64{
		"deletion": unix.FAN_DELETE, "move": unix.FAN_MOVED_FROM, "rename": unix.FAN_RENAME,
	} {
		detector := new(Watcher)
		detector.mode = ModeDFIDName
		detector.path = t.TempDir()
		detector.queue = watcher.NewQueue(4)
		detector.refreshAll = make(chan struct{}, 1)

		detector.unresolvedFID(departure)

		if detector.coverageLost.Load() || len(detector.refreshAll) != 0 {
			t.Fatal("an unresolved file", name, "dropped directory marks")
		}

		detector.unresolvedFID(unix.FAN_ONDIR | departure)

		if !detector.coverageLost.Load() || len(detector.refreshAll) != 1 {
			t.Fatal("an unresolved directory", name, "kept stale marks", detector.coverageLost.Load(),
				len(detector.refreshAll))
		}

		if detector.Covers(filepath.Join(detector.path, "conf.d", "file")) {
			t.Fatal("stale coverage still suppresses events under the departed directory after a", name)
		}

		// A recursive removal resolves none of its nested directories: each must not raise a loss alert.
		if detector.Dirty() || !detector.ReconciliationPending() {
			t.Fatal("an unresolved directory", name, "reported a loss instead of requesting reconciliation")
		}
	}
}

// A directory whose parent became a file or a symlink to itself before its marks were installed is gone like any
// other: the parent has its own event.
func TestDirectoryBelowReplacedParentIsNotCoverageLoss(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		replace func(parent string) error
		name    string
	}{
		{func(parent string) error { return os.WriteFile(parent, nil, 0o600) }, "a file"},
		{func(parent string) error { return os.Symlink(parent, parent) }, "a looping symlink"},
	} {
		root := t.TempDir()
		parent := filepath.Join(root, "parent")

		err := test.replace(parent)
		if err != nil {
			t.Fatal(err)
		}

		err = rememberedTree(t, root).markTree(filepath.Join(parent, "directory"), nil)
		if err != nil {
			t.Errorf("a directory below %s was reported as lost coverage: %v", test.name, err)
		}
	}
}

// A file root marks its parent, which also holds siblings outside the root: the watcher drops their events, so it
// must not claim them and suppress inotify's, as when another source's directory root is moved into place.
func TestFileRootDoesNotCoverItsSiblings(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()

	detector := rememberedTree(t, parent)
	detector.path = filepath.Join(parent, "fstab")

	err := os.WriteFile(detector.path, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	if !detector.Covers(detector.path) {
		t.Fatal("the file root lost its own coverage")
	}

	if detector.Covers(filepath.Join(parent, "ssh")) {
		t.Fatal("the file root covered a sibling it ignores")
	}

	now := time.Now()
	if detector.needsCoverageRefresh(now, now) {
		t.Fatal("healthy file root coverage requested a full walk")
	}
}

// rememberedTree returns a rootless watcher that remembers the current identity of each directory.
func rememberedTree(t *testing.T, root string, directories ...string) *Watcher {
	t.Helper()

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	detector := new(Watcher)
	detector.fd = -1 // Any fanotify_mark call fails, which proves that a directory is marked again.
	detector.mode = ModeDFIDName
	detector.matcher = matcher
	detector.queue = watcher.NewQueue(1)
	detector.path = root
	detector.refreshPaths = make(chan string, 1)
	detector.refreshAll = make(chan struct{}, 1)

	for _, directory := range append([]string{root}, directories...) {
		var stat unix.Stat_t

		err = unix.Lstat(directory, &stat)
		if err != nil {
			t.Fatal(err)
		}

		// The whole fixture lives on the root's filesystem.
		detector.device = stat.Dev
		detector.rememberMark(directory, identityOf(t, directory), 0)
	}

	return detector
}

// assertRecreatedTreeUncovered requires companion events below the recreated tree while it is unmarked.
func assertRecreatedTreeUncovered(t *testing.T, name string, detector *Watcher, root, recreated, nested string) {
	t.Helper()

	if detector.Covers(filepath.Join(recreated, "file")) || detector.Covers(filepath.Join(nested, "file")) {
		t.Fatal(name, "unmarked recreated directory suppressed companion events")
	}

	if !detector.Covers(filepath.Join(root, "file")) || detector.Dirty() {
		t.Fatal(name, "the surviving parent lost its coverage")
	}
}

func TestRemountedFileRootMarksItsParentAgain(t *testing.T) {
	t.Parallel()
	parent := t.TempDir()
	root := filepath.Join(parent, "file")

	err := os.WriteFile(root, nil, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	detector := rememberedTree(t, parent)
	detector.path = root
	detector.Remount(root)

	if detector.Covers(root) {
		t.Fatal("stale parent mark suppresses companion events")
	}

	select {
	case path := <-detector.refreshPaths:
		if path != root || detector.markTree(path, nil) == nil {
			t.Fatal("parent mark was reused")
		}
	default:
		t.Fatal("no refresh queued")
	}
}

// The directory that holds a directory root answers for the root's own name only, and only while it is the marked one.
func TestRootParentCoversTheRootOnly(t *testing.T) {
	t.Parallel()
	parent := filepath.Join(t.TempDir(), "parent")
	root := filepath.Join(parent, "site")

	err := os.MkdirAll(root, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	detector := rememberedTree(t, root)
	if detector.Covers(root) {
		t.Fatal("a root was covered without a mark on its parent")
	}

	detector.rootParent = identityOf(t, parent)
	if !detector.Covers(root) || detector.Covers(filepath.Join(parent, "access.log")) {
		t.Fatal("the marked parent does not cover the root, or covers a sibling")
	}

	err = os.Rename(parent, parent+".old")
	if err == nil {
		err = os.MkdirAll(root, 0o700)
	}

	if err != nil {
		t.Fatal(err)
	}

	if detector.Covers(root) {
		t.Fatal("a replaced parent still covers the root")
	}

	// This watcher cannot mark anything: the failed mark must be forgotten without reporting a loss.
	detector.markRootParent()

	if detector.rootParent != (watcher.DirectoryIdentity{}) || detector.Dirty() {
		t.Fatal("a parent without a mark kept its coverage or reported a loss")
	}
}
