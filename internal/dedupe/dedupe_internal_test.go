package dedupe

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/integrity"
)

// secondCopy is the third file duplicates writes with the prefix "file-".
const secondCopy = "file-2"

// blamedSource is the first file duplicates writes with the prefix "file-", and so its group's source.
const blamedSource = "file-0"

func listed(records []integrity.Record) Records {
	return func(ctx context.Context, visit func(integrity.Record) error) error {
		for _, record := range records {
			err := ctx.Err()
			if err == nil {
				err = visit(record)
			}

			if err != nil {
				return err
			}
		}

		return nil
	}
}

func runOnce(
	t *testing.T, records []integrity.Record, roots []string, kernel func(int, *unix.FileDedupeRange) error,
) (Summary, error) {
	t.Helper()

	return deduplicate(t.Context(), listed(records), integrity.NewScanner(1, 1), roots, matcher(t), nil, 0, kernel)
}

func matcher(t *testing.T, patterns ...string) *exclude.Matcher {
	t.Helper()

	result, err := exclude.New(patterns...)
	if err != nil {
		t.Fatal(err)
	}

	return result
}

// duplicates writes count files holding size bytes of fill and returns their observed records.
func duplicates(t *testing.T, root, prefix string, count, size int, fill string) []integrity.Record {
	t.Helper()

	records := make([]integrity.Record, 0, count)

	for index := range count {
		path := filepath.Join(root, prefix+strconv.Itoa(index))

		err := os.WriteFile(path, []byte(strings.Repeat(fill, size)), 0o600)
		if err != nil {
			t.Fatal(err)
		}

		record, err := integrity.NewScanner(1, 1).Observe(t.Context(), path, "sha256", true, nil)
		if err != nil {
			t.Fatal(err)
		}

		records = append(records, record)
	}

	return records
}

func pathOf(t *testing.T, fd int64) string {
	t.Helper()

	path, err := os.Readlink("/proc/self/fd/" + strconv.FormatInt(fd, 10))
	if err != nil {
		t.Fatal(err)
	}

	return path
}

// request records one FIDEDUPERANGE call as the fake kernel saw it.
type request struct {
	destinations []string
	offset       uint64
	length       uint64
}

// fakeKernel answers every destination with the status its name selects, SAME by default.
func fakeKernel(t *testing.T, statuses map[string]int32, calls *[]request) func(int, *unix.FileDedupeRange) error {
	t.Helper()

	return func(_ int, value *unix.FileDedupeRange) error {
		call := request{destinations: nil, offset: value.Src_offset, length: value.Src_length}

		for index := range value.Info {
			path := pathOf(t, value.Info[index].Dest_fd)
			call.destinations = append(call.destinations, filepath.Base(path))

			if value.Info[index].Dest_offset != value.Src_offset {
				t.Errorf("destination offset %d for source offset %d", value.Info[index].Dest_offset, value.Src_offset)
			}

			value.Info[index].Status = statuses[filepath.Base(path)]
			if value.Info[index].Status == unix.FILE_DEDUPE_RANGE_SAME {
				value.Info[index].Bytes_deduped = value.Src_length
			}
		}

		*calls = append(*calls, call)

		return nil
	}
}

func TestCollectGroupsOnlyComparableCandidates(t *testing.T) {
	t.Parallel()

	const size = integrity.MinimumSharedSize

	record := func(path, hash string, size int64, inode uint64) integrity.Record {
		return integrity.Record{
			Path: []byte(path), Type: integrity.TypeRegular, Algorithm: "sha256", Hash: hash,
			Size: size, Device: 1, Inode: inode,
		}
	}

	directory := record("/srv/directory", "aa", size, 10)
	directory.Type = integrity.TypeDirectory
	otherAlgorithm := record("/srv/blake3", "aa", size, 11)
	otherAlgorithm.Algorithm = "blake3"

	records := []integrity.Record{
		record("/srv/a", "aa", size, 1),
		record("/srv/b", "aa", size, 2),
		record("/srv/hardlink-of-a", "aa", size, 1),
		record("/srv/different", "bb", size, 3),
		record("/srv/unique-size", "aa", size+1, 4),
		record("/srv/unhashed", "", size, 5),
		record("/srv/small", "cc", size-1, 6),
		record("/srv/small-copy", "cc", size-1, 7),
		record("/elsewhere/c", "aa", size, 8),
		record("/srv/excluded/d", "aa", size, 9),
		directory,
		otherAlgorithm,
		record("/srv/large-1", "dd", 2*size, 12),
		record("/srv/large-2", "dd", 2*size, 13),
	}

	groups, err := collect(t.Context(), listed(records), []string{"/srv"}, matcher(t, "/srv/excluded"))
	if err != nil {
		t.Fatal(err)
	}

	got := make([][]string, 0, len(groups))

	for _, group := range groups {
		paths := make([]string, 0, len(group))
		for _, member := range group {
			paths = append(paths, string(member.Path))
		}

		got = append(got, paths)
	}

	want := [][]string{{"/srv/large-1", "/srv/large-2"}, {"/srv/a", "/srv/b"}}
	if !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("groups %v, want %v", got, want)
	}
}

func TestRunSharesInChunksAndBatches(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := append(
		duplicates(t, root, "small-", batchFiles+2, integrity.MinimumSharedSize, "s"),
		duplicates(t, root, "large-", 2, chunkBytes+integrity.MinimumSharedSize, "l")...,
	)

	var calls []request

	summary, err := runOnce(t, records, []string{root}, fakeKernel(t, nil, &calls))
	if err != nil {
		t.Fatal(err)
	}

	want := []request{
		{destinations: []string{"large-1"}, offset: 0, length: chunkBytes},
		{destinations: []string{"large-1"}, offset: chunkBytes, length: integrity.MinimumSharedSize},
		{destinations: names("small-", 1, batchFiles+1), offset: 0, length: integrity.MinimumSharedSize},
		{destinations: []string{"small-" + strconv.Itoa(batchFiles+1)}, offset: 0, length: integrity.MinimumSharedSize},
	}
	if !slices.EqualFunc(calls, want, func(first, second request) bool {
		return slices.Equal(first.destinations, second.destinations) && first.offset == second.offset &&
			first.length == second.length
	}) {
		t.Fatalf("requests %+v, want %+v", calls, want)
	}

	if summary.Groups != 2 || summary.Files != batchFiles+2 ||
		summary.Bytes != (batchFiles+2)*integrity.MinimumSharedSize+chunkBytes || len(summary.Errors) != 0 {
		t.Fatalf("summary %+v", summary)
	}
}

func names(prefix string, first, last int) []string {
	result := make([]string, 0, last-first)
	for index := first; index < last; index++ {
		result = append(result, prefix+strconv.Itoa(index))
	}

	return result
}

func TestRunCountsEachRefusal(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 6, integrity.MinimumSharedSize, "x")

	// file-5 changes after hashing: it is skipped without asking the kernel.
	err := os.Chtimes(filepath.Join(root, "file-5"), time.Time{}, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}

	var calls []request

	statuses := map[string]int32{
		"file-1":   unix.FILE_DEDUPE_RANGE_DIFFERS,
		secondCopy: -int32(unix.EXDEV),
		"file-3":   -int32(unix.EROFS),
		"file-4":   -int32(unix.EOPNOTSUPP),
	}

	summary, err := runOnce(t, records, []string{root}, fakeKernel(t, statuses, &calls))
	if err != nil {
		t.Fatal(err)
	}

	// file-2, alone on its filesystem, has no other member to share with.
	if len(calls) != 1 || summary.Files != 0 || summary.Differs != 1 || summary.Changed != 1 ||
		summary.Unsupported != 1 || len(summary.Errors) != 1 || summary.Errors["EROFS"] != 1 {
		t.Fatalf("summary %+v after %+v", summary, calls)
	}
}

func TestRunRegroupsOtherFilesystems(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	var calls []request

	// file-1 and file-2 share one filesystem, apart from file-0.
	exdev := map[string]int32{"file-1": -int32(unix.EXDEV), secondCopy: -int32(unix.EXDEV)}
	first := fakeKernel(t, exdev, &calls)
	second := fakeKernel(t, nil, &calls)
	kernel := func(source int, value *unix.FileDedupeRange) error {
		if len(calls) == 0 {
			return first(source, value)
		}

		return second(source, value)
	}

	summary, err := runOnce(t, records, []string{root}, kernel)
	if err != nil || len(calls) != 2 || !slices.Equal(calls[1].destinations, []string{secondCopy}) ||
		summary.Files != 1 || summary.Unsupported != 0 {
		t.Fatalf("summary %+v after %+v: %v", summary, calls, err)
	}
}

func TestRunRefusedRequestRefusesEveryDestination(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	summary, err := runOnce(
		t,
		records,
		[]string{root},
		func(int, *unix.FileDedupeRange) error { return unix.EOPNOTSUPP },
	)
	if err != nil || summary.Unsupported != 2 || summary.Files != 0 || len(summary.Errors) != 0 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
}

func TestMemoSkipsSharedPairsUntilAFileChanges(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")
	memo := &Memo{}

	var calls []request

	kernel := fakeKernel(t, nil, &calls)
	scanner := integrity.NewScanner(1, 1)

	for pass, want := range []struct{ files, known int }{{files: 2, known: 0}, {files: 0, known: 2}} {
		summary, err := deduplicate(t.Context(), listed(records), scanner, []string{root}, matcher(t), memo, 0, kernel)
		if err != nil || summary.Files != want.files || summary.Known != want.known {
			t.Fatalf("pass %d: %+v: %v", pass, summary, err)
		}
	}

	if len(calls) != 1 {
		t.Fatal("known pairs asked the kernel again:", calls)
	}

	// A new version of file-2 is no known pair.
	err := os.Chtimes(filepath.Join(root, secondCopy), time.Time{}, time.Unix(1, 0))
	if err == nil {
		records[2], err = scanner.Observe(t.Context(), filepath.Join(root, secondCopy), "sha256", true, nil)
	}

	if err != nil {
		t.Fatal(err)
	}

	summary, err := deduplicate(t.Context(), listed(records), scanner, []string{root}, matcher(t), memo, 0, kernel)
	if err != nil || summary.Files != 1 || summary.Known != 1 {
		t.Fatalf("after a change: %+v: %v", summary, err)
	}
}

func TestRunStopsWhenCancelled(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 2, chunkBytes+integrity.MinimumSharedSize, "x")
	ctx, cancel := context.WithCancel(t.Context())
	calls := 0

	summary, err := deduplicate(
		ctx,
		listed(records),
		integrity.NewScanner(1, 1),
		[]string{root},
		matcher(t),
		&Memo{},
		0,
		func(int, *unix.FileDedupeRange) error {
			calls++

			cancel()

			return nil
		},
	)
	if err == nil || calls != 1 || summary.Files != 0 {
		t.Fatalf("cancelled pass: %+v after %d requests: %v", summary, calls, err)
	}
}

// sized skips unless directory's filesystem reports its size: one that does cannot be all free while it
// holds the test's files, so a pass requiring 100% free space finds it low.
func sized(t *testing.T, directory string) {
	t.Helper()

	var stat unix.Statfs_t

	err := unix.Statfs(directory, &stat)
	if err != nil {
		t.Fatal(err)
	}

	if stat.Blocks == 0 {
		t.Skip("filesystem reports no size:", directory)
	}
}

func isProbe(source int, value *unix.FileDedupeRange) bool {
	return len(value.Info) == 0 || (len(value.Info) == 1 && value.Info[0].Dest_fd == int64(source) &&
		value.Src_offset == value.Info[0].Dest_offset && value.Src_length == 1)
}

// probed counts capability probes and passes other requests to kernel.
func probed(
	kernel func(int, *unix.FileDedupeRange) error, probe error, probes *int,
) func(int, *unix.FileDedupeRange) error {
	return func(source int, value *unix.FileDedupeRange) error {
		if isProbe(source, value) {
			*probes++

			return probe
		}

		return kernel(source, value)
	}
}

func TestRunLeavesFilesUnsharedWhenSpaceIsLow(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sized(t, root)

	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")
	memo := &Memo{}
	probes := 0

	var calls []request

	kernel := probed(fakeKernel(t, nil, &calls), nil, &probes)
	scanner := integrity.NewScanner(1, 1)

	for pass, want := range []struct{ minFree, files, known, low, calls, probes int }{
		{minFree: 100, files: 0, known: 0, low: 2, calls: 0, probes: 1},
		{minFree: 0, files: 2, known: 0, low: 0, calls: 1, probes: 1},
		// Pairs already sharing stay known while the filesystem is low, so no later pass asks again.
		{minFree: 100, files: 0, known: 2, low: 0, calls: 1, probes: 2},
		{minFree: 0, files: 0, known: 2, low: 0, calls: 1, probes: 2},
	} {
		summary, err := deduplicate(
			t.Context(),
			listed(records),
			scanner,
			[]string{root},
			matcher(t),
			memo,
			want.minFree,
			kernel,
		)
		if err != nil || summary.Files != want.files || summary.Known != want.known || summary.LowSpace != want.low ||
			len(calls) != want.calls || probes != want.probes || len(summary.Errors) != 0 {
			t.Fatalf("pass %d: %+v after %d requests and %d probes: %v", pass, summary, len(calls), probes, err)
		}
	}
}

// A filesystem that cannot share at all reports so, however full it is.
func TestRunCountsUnsupportedFilesystemsLowOnSpace(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sized(t, root)

	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	summary, err := deduplicate(
		t.Context(),
		listed(records),
		integrity.NewScanner(1, 1),
		[]string{root},
		matcher(t),
		nil,
		100,
		func(int, *unix.FileDedupeRange) error { return unix.EOPNOTSUPP },
	)
	if err != nil || summary.Unsupported != 2 || summary.LowSpace != 0 || len(summary.Errors) != 0 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
}

func TestRunRegroupsMembersBesideAFilesystemLowOnSpace(t *testing.T) {
	t.Parallel()

	first, second := otherFilesystem(t), t.TempDir()
	sized(t, first)
	sized(t, second)

	records := append(
		duplicates(t, first, "near-", 2, integrity.MinimumSharedSize, "x"),
		duplicates(t, second, "far-", 2, integrity.MinimumSharedSize, "x")...,
	)
	memo := &Memo{}
	probes := 0

	var calls []request

	elsewhere := map[string]int32{"far-0": -int32(unix.EXDEV), "far-1": -int32(unix.EXDEV)}
	otherFilesystems := probed(fakeKernel(t, elsewhere, &calls), nil, &probes)
	subvolumes := probed(fakeKernel(t, nil, &calls), nil, &probes)

	// Each filesystem's own source leaves its other member unshared. Devices that the kernel accepts in one
	// request, as btrfs does with subvolumes, are one filesystem: the first source leaves the whole group
	// unshared, and once it has shared with it, those pairs stay known instead of regrouping.
	for pass, want := range []struct {
		kernel                             func(int, *unix.FileDedupeRange) error
		minFree, files, known, low, probes int
	}{
		{kernel: otherFilesystems, minFree: 100, files: 0, known: 0, low: 2, probes: 2},
		{kernel: subvolumes, minFree: 100, files: 0, known: 0, low: 3, probes: 3},
		{kernel: subvolumes, minFree: 0, files: 3, known: 0, low: 0, probes: 3},
		{kernel: subvolumes, minFree: 100, files: 0, known: 3, low: 0, probes: 4},
	} {
		summary, err := deduplicate(t.Context(), listed(records), integrity.NewScanner(1, 1), []string{first, second},
			matcher(t), memo, want.minFree, want.kernel)
		if err != nil || summary.Groups != 1 || summary.Files != want.files || summary.Known != want.known ||
			summary.LowSpace != want.low || probes != want.probes {
			t.Fatalf("pass %d: %+v after %+v and %d probes: %v", pass, summary, calls, probes, err)
		}
	}
}

// otherFilesystem returns a temporary directory on another filesystem than t.TempDir, or skips.
func otherFilesystem(t *testing.T) string {
	t.Helper()

	//nolint:usetesting // t.TempDir cannot choose another filesystem than TMPDIR's.
	directory, err := os.MkdirTemp("/dev/shm", "fsledger-dedupe-")
	if err != nil {
		t.Skip("no second temporary filesystem:", err)
	}

	t.Cleanup(func() {
		removeErr := os.RemoveAll(directory)
		if removeErr != nil {
			t.Error(removeErr)
		}
	})

	var first, second unix.Stat_t

	err = errors.Join(unix.Stat(directory, &first), unix.Stat(t.TempDir(), &second))
	if err != nil || first.Dev == second.Dev {
		t.Skip("no second temporary filesystem:", err)
	}

	return directory
}

// A source whose filesystem cannot share has the whole request refused, with no status for each
// destination: destinations on another filesystem must still be grouped with a source of their own.
func TestRunRegroupsWhenTheSourceFilesystemCannotShare(t *testing.T) {
	t.Parallel()

	refusing, sharing := otherFilesystem(t), t.TempDir()
	records := append(
		duplicates(t, refusing, "file-", 2, integrity.MinimumSharedSize, "x"),
		duplicates(t, sharing, "file-", 2, integrity.MinimumSharedSize, "x")...,
	)
	slices.SortFunc(records, func(first, second integrity.Record) int {
		return slices.Compare(first.Path, second.Path)
	})

	var calls []request

	sharingKernel := fakeKernel(t, nil, &calls)
	kernel := func(source int, value *unix.FileDedupeRange) error {
		if strings.HasPrefix(pathOf(t, int64(source)), refusing) {
			return unix.EOPNOTSUPP
		}

		return sharingKernel(source, value)
	}

	summary, err := runOnce(t, records, []string{refusing, sharing}, kernel)
	if err != nil || summary.Files != 1 || summary.Unsupported != 1 || len(calls) != 1 {
		t.Fatalf("summary %+v after %+v: %v", summary, calls, err)
	}
}

// Bytes count only files that end up sharing: a later chunk that differs takes back the earlier ones.
func TestRunCountsBytesOfSharedFilesOnly(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 2, chunkBytes+integrity.MinimumSharedSize, "x")

	summary, err := runOnce(t, records, []string{root}, func(_ int, value *unix.FileDedupeRange) error {
		value.Info[0].Status = unix.FILE_DEDUPE_RANGE_SAME

		value.Info[0].Bytes_deduped = value.Src_length
		if value.Src_offset > 0 {
			value.Info[0].Status = unix.FILE_DEDUPE_RANGE_DIFFERS
		}

		return nil
	})
	if err != nil || summary.Bytes != 0 || summary.Files != 0 || summary.Differs != 1 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
}

// A destination rewritten after it was opened is changed, whatever the kernel then says about it.
func TestRunCountsDestinationsChangedAfterOpeningAsChanged(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 2, integrity.MinimumSharedSize, "x")

	summary, err := runOnce(t, records, []string{root}, func(_ int, value *unix.FileDedupeRange) error {
		value.Info[0].Status = -int32(unix.EINVAL)

		return os.Truncate(filepath.Join(root, "file-1"), 0)
	})
	if err != nil || summary.Changed != 1 || summary.Unsupported != 0 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
}

// A source that differs from every target, as after silent corruption, is counted once; the targets still
// share with each other instead of failing on every pass while that source sorts first.
func TestRunBlamesASourceEveryTargetDiffersFrom(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	var calls []request

	sharing := fakeKernel(t, nil, &calls)
	kernel := func(source int, value *unix.FileDedupeRange) error {
		if filepath.Base(pathOf(t, int64(source))) == blamedSource {
			for index := range value.Info {
				value.Info[index].Status = unix.FILE_DEDUPE_RANGE_DIFFERS
			}

			return nil
		}

		return sharing(source, value)
	}

	summary, err := runOnce(t, records, []string{root}, kernel)
	if err != nil || summary.Differs != 1 || summary.Files != 1 || len(calls) != 1 ||
		!slices.Equal(calls[0].destinations, []string{secondCopy}) {
		t.Fatalf("summary %+v after %+v: %v", summary, calls, err)
	}
}

// Blamed once, a source serves no later batch of its group: a last batch with a single target would blame that
// target instead, and drop it from the members that can still share with each other.
func TestRunBlamesASourceOnceAcrossBatches(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", batchFiles+2, integrity.MinimumSharedSize, "x")

	var (
		calls  []request
		blamed int
	)

	sharing := fakeKernel(t, nil, &calls)
	kernel := func(source int, value *unix.FileDedupeRange) error {
		if filepath.Base(pathOf(t, int64(source))) == blamedSource {
			blamed++

			for index := range value.Info {
				value.Info[index].Status = unix.FILE_DEDUPE_RANGE_DIFFERS
			}

			return nil
		}

		return sharing(source, value)
	}

	summary, err := runOnce(t, records, []string{root}, kernel)
	if err != nil || blamed != 1 || summary.Differs != 1 || summary.Files != batchFiles {
		t.Fatalf("summary %+v after %d requests from the blamed source: %v", summary, blamed, err)
	}
}

// A source that changed after opening is counted as changed, not its targets.
func TestRunBlamesASourceThatChanged(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	var calls []request

	sharing := fakeKernel(t, nil, &calls)
	kernel := func(source int, value *unix.FileDedupeRange) error {
		if filepath.Base(pathOf(t, int64(source))) == blamedSource {
			// The kernel refuses the whole request once the source is shorter than the range.
			return errors.Join(os.Truncate(filepath.Join(root, blamedSource), 0), unix.EINVAL)
		}

		return sharing(source, value)
	}

	summary, err := runOnce(t, records, []string{root}, kernel)
	if err != nil || summary.Changed != 1 || summary.Files != 1 || summary.Unsupported != 0 {
		t.Fatalf("summary %+v after %+v: %v", summary, calls, err)
	}
}

// On one filesystem low on space, the probe can be the only kernel request of a group.
func TestCancelDuringLowSpaceProbe(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	sized(t, root)
	records := slices.Concat(
		duplicates(t, root, "a-", 2, integrity.MinimumSharedSize, "a"),
		duplicates(t, root, "b-", 2, integrity.MinimumSharedSize, "b"),
	)

	memo := &Memo{}
	scanner := integrity.NewScanner(1, 1)
	roots := []string{root}

	var calls []request

	// Only the second group was shared before the interrupted pass.
	resume := func(entries []integrity.Record) Summary {
		t.Helper()

		summary, err := deduplicate(t.Context(), listed(entries), scanner, roots, matcher(t), memo, 0,
			fakeKernel(t, nil, &calls))
		if err != nil {
			t.Fatal(err)
		}

		return summary
	}

	if resume(records[2:]).Files != 1 {
		t.Fatal("second pair was not shared")
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	probes := 0
	kernel := func(source int, request *unix.FileDedupeRange) error {
		if !isProbe(source, request) {
			t.Fatal("attempted to share files on a full filesystem")
		}

		probes++

		cancel()

		return nil
	}

	summary, err := deduplicate(ctx, listed(records), scanner, roots, matcher(t), memo, 100, kernel)
	if !errors.Is(err, context.Canceled) || probes != 1 || summary.LowSpace != 0 {
		t.Fatalf("got %+v after %d probes, want interruption at the first probe: %v", summary, probes, err)
	}

	if resumed := resume(records); resumed.Files != 1 || resumed.Known != 1 {
		t.Fatalf("the interrupted pass forgot an unvisited pair: %+v", resumed)
	}
}

func TestRunRechecksChangedSourceOnDestinationRefusals(t *testing.T) {
	t.Parallel()

	for _, statuses := range [][]int32{
		{-int32(unix.EINVAL), -int32(unix.EINVAL)},
		{unix.FILE_DEDUPE_RANGE_DIFFERS, unix.FILE_DEDUPE_RANGE_DIFFERS, -int32(unix.EXDEV)},
	} {
		root := t.TempDir()
		records := duplicates(t, root, "file-", len(statuses)+1, integrity.MinimumSharedSize, "x")

		var calls []request

		sharing := fakeKernel(t, map[string]int32{"file-3": -int32(unix.EXDEV)}, &calls)
		kernel := func(source int, value *unix.FileDedupeRange) error {
			if filepath.Base(pathOf(t, int64(source))) != blamedSource {
				return sharing(source, value)
			}

			for index, status := range statuses {
				value.Info[index].Status = status
			}

			return os.Truncate(filepath.Join(root, blamedSource), 0)
		}

		summary, err := runOnce(t, records, []string{root}, kernel)
		if err != nil || summary.Changed != 1 || summary.Files != 1 || summary.Unsupported != 0 ||
			summary.Differs != 0 {
			t.Errorf("summary %+v for %v: %v", summary, statuses, err)
		}
	}
}

func TestRunRegroupsTargetsOfIncompatibleSource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	for _, refusal := range []int32{-int32(unix.EINVAL), -int32(unix.ETXTBSY)} {
		var calls []request

		sharing := fakeKernel(t, nil, &calls)
		kernel := func(source int, value *unix.FileDedupeRange) error {
			if filepath.Base(pathOf(t, int64(source))) != blamedSource {
				return sharing(source, value)
			}

			for index := range value.Info {
				value.Info[index].Status = refusal
			}

			return nil
		}

		summary, err := runOnce(t, records, []string{root}, kernel)
		if err != nil || summary.Files != 1 || summary.Unsupported != 1 || len(calls) != 1 {
			t.Errorf("summary %+v for %v: %v", summary, refusal, err)
		}
	}
}

func TestXFSProbeReachesReflinkCheckWithoutSharing(t *testing.T) {
	t.Parallel()

	for status, want := range map[int32]bool{
		-int32(unix.EOPNOTSUPP): false, -int32(unix.EINVAL): true, -int32(unix.EPERM): true, 0: true,
	} {
		work := new(pass)

		work.ioctl = func(source int, value *unix.FileDedupeRange) error {
			if !isProbe(source, value) || len(value.Info) == 0 {
				t.Fatal("probe must reach the driver with an overlapping destination")
			}

			value.Info[0].Status = status

			return nil
		}
		if work.canShare(5, true) != want {
			t.Errorf("wrong XFS support for status %d", status)
		}
	}
}

func TestRunKeepsCompatibleSourceForLaterBatches(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", batchFiles+2, integrity.MinimumSharedSize, "x")

	// Only the first and last files share a layout. The intervening batch has another.
	other := func(fd int64) bool {
		name := filepath.Base(pathOf(t, fd))

		return name != blamedSource && name != "file-"+strconv.Itoa(batchFiles+1)
	}

	summary, err := runOnce(t, records, []string{root}, func(source int, value *unix.FileDedupeRange) error {
		for index := range value.Info {
			target := &value.Info[index]
			if other(int64(source)) == other(target.Dest_fd) {
				target.Bytes_deduped = value.Src_length
			} else {
				target.Status = -int32(unix.EINVAL)
			}
		}

		return nil
	})
	if err != nil || summary.Files != batchFiles || summary.Unsupported != 1 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
}

func TestRunCountsChangedBatchBeforeRegrouping(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	records := duplicates(t, root, "file-", 3, integrity.MinimumSharedSize, "x")

	summary, err := runOnce(t, records, []string{root}, func(_ int, value *unix.FileDedupeRange) error {
		for index := range value.Info {
			target := &value.Info[index]
			target.Status = -int32(unix.EINVAL)

			err := os.Truncate(pathOf(t, target.Dest_fd), 0)
			if err != nil {
				t.Fatal(err)
			}
		}

		return nil
	})
	if err != nil || summary.Changed != 2 || summary.Unsupported != 0 || summary.Files != 0 {
		t.Fatalf("summary %+v: %v", summary, err)
	}
}
