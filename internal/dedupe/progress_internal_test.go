package dedupe

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/integrity"
)

func TestRunCompletesShortDedupeRangesBeforeMemoizing(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	const size = integrity.MinimumSharedSize

	records := duplicates(t, root, "file-", 3, size, "x")

	var offsets []uint64

	memo := &Memo{}
	kernel := func(_ int, value *unix.FileDedupeRange) error {
		offsets = append(offsets, value.Src_offset)
		for index := range value.Info {
			count := value.Src_length
			if filepath.Base(pathOf(t, value.Info[index].Dest_fd)) == secondCopy {
				count = min(count, size/4)
			}

			value.Info[index].Bytes_deduped = count
		}

		return nil
	}

	summary, err := deduplicate(
		t.Context(),
		listed(records),
		integrity.NewScanner(1, 1),
		[]string{root},
		matcher(t),
		memo,
		0,
		kernel,
	)
	if err != nil || summary.Files != 2 || summary.Bytes != 2*size || len(summary.Errors) != 0 {
		t.Fatalf("short ranges: %+v: %v", summary, err)
	}

	if !slices.Equal(offsets, []uint64{0, size / 4, size / 2, 3 * size / 4}) {
		t.Fatalf("unprocessed suffix skipped: offsets %v", offsets)
	}

	summary, err = deduplicate(
		t.Context(),
		listed(records),
		integrity.NewScanner(1, 1),
		[]string{root},
		matcher(t),
		memo,
		0,
		kernel,
	)
	if err != nil || summary.Known != 2 || len(offsets) != 4 {
		t.Fatalf("completed pairs not remembered: %+v: %v", summary, err)
	}
}

func TestRunRejectsInvalidDedupeProgress(t *testing.T) {
	t.Parallel()

	for _, count := range []uint64{0, integrity.MinimumSharedSize + 1} {
		root := t.TempDir()
		records := duplicates(t, root, "file-", 2, integrity.MinimumSharedSize, "x")
		memo := &Memo{}
		calls := 0
		kernel := func(_ int, value *unix.FileDedupeRange) error {
			calls++
			value.Info[0].Bytes_deduped = count

			return nil
		}

		for range 2 {
			summary, err := deduplicate(
				t.Context(),
				listed(records),
				integrity.NewScanner(1, 1),
				[]string{root},
				matcher(t),
				memo,
				0,
				kernel,
			)
			if err != nil || summary.Files != 0 || summary.Bytes != 0 || summary.Known != 0 ||
				summary.Errors["other"] != 1 {
				t.Fatalf("invalid progress %d was accepted: %+v: %v", count, summary, err)
			}
		}

		if calls != 2 {
			t.Fatalf("invalid result memoized or retried without progress: %d calls", calls)
		}
	}
}
