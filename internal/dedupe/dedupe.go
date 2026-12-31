// Package dedupe makes identical regular files recorded in a dedupe repository's catalog share their
// extents, as duperemove does from its hashfile: equal sizes and whole-file hashes select candidates, and
// the kernel compares the bytes before sharing them, so a hash collision costs only I/O.
package dedupe

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"os"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/pathutil"
	"github.com/inode64/fsledger/internal/resource"
)

const (
	// chunkBytes bounds each request to the unit btrfs dedupes in, so cancellation is checked between
	// chunks; the kernel would silently cut a request at 1 GiB.
	chunkBytes = 16 << 20
	// batchFiles bounds the destinations of one request, and so the descriptors open at once.
	batchFiles = 16
)

// Summary counts one pass. Bytes are those the kernel compared and found shared, not space freed: extents
// already shared, or kept by snapshots, count again. Known destinations were skipped as already sharing
// their source's extents; Changed ones no longer had the version the catalog hashed; LowSpace ones were
// left unshared on a filesystem with less free space than the pass requires.
type Summary struct {
	Errors      map[string]int `json:"errors,omitempty"`
	Bytes       int64          `json:"bytes"`
	Groups      int            `json:"groups"`
	Files       int            `json:"files"`
	Known       int            `json:"known"`
	Differs     int            `json:"differs"`
	Changed     int            `json:"changed"`
	Unsupported int            `json:"unsupported"`
	LowSpace    int            `json:"low_space"`
}

// Records visits a catalog's current records, as catalog.Store.Records does.
type Records func(context.Context, func(integrity.Record) error) error

// Memo remembers destinations a daemon already made share their source's extents, by the versions of
// both. Deduplication changes neither version, so later passes skip such pairs until one file changes
// instead of making the kernel compare every duplicate again.
type Memo struct {
	shared map[pair]struct{}
}

type version struct {
	size, mtime, ctime int64
	inode, device      uint64
}

type pair struct {
	source, destination version
}

func versionOf(record *integrity.Record) version {
	return version{
		size: record.Size, mtime: record.Mtime, ctime: record.Ctime, inode: record.Inode, device: record.Device,
	}
}

type key struct {
	algorithm, hash string
	size            int64
}

type member struct {
	file   *os.File
	record integrity.Record
}

type pass struct {
	scanner *integrity.Scanner
	summary *Summary
	known   map[pair]struct{}
	shared  map[pair]struct{}
	// ioctl issues FIDEDUPERANGE; tests replace it.
	ioctl func(int, *unix.FileDedupeRange) error
	// minFree is the free space, as a percentage of its filesystem, a source needs to share its extents.
	minFree int
}

// Run makes the identical files recorded within roots share extents, largest first, taking one slot of
// the scanner's budget per request. A nil memo deduplicates every candidate again. Files on a filesystem
// with less than minFree percent of its size free stay unshared.
func Run(
	ctx context.Context,
	records Records,
	scanner *integrity.Scanner,
	roots []string,
	matcher *exclude.Matcher,
	memo *Memo,
	minFree int,
) (Summary, error) {
	return deduplicate(ctx, records, scanner, roots, matcher, memo, minFree, unix.IoctlFileDedupeRange)
}

func deduplicate(
	ctx context.Context,
	records Records,
	scanner *integrity.Scanner,
	roots []string,
	matcher *exclude.Matcher,
	memo *Memo,
	minFree int,
	ioctl func(int, *unix.FileDedupeRange) error,
) (Summary, error) {
	var summary Summary

	summary.Errors = make(map[string]int)

	groups, err := collect(ctx, records, roots, matcher)
	if err != nil {
		return summary, err
	}

	summary.Groups = len(groups)

	work := pass{
		scanner: scanner, summary: &summary, known: nil, shared: nil, minFree: minFree, ioctl: ioctl,
	}
	if memo != nil {
		work.known = memo.shared
		work.shared = make(map[pair]struct{})
	}

	for _, group := range groups {
		err = work.group(ctx, group)
		if err != nil {
			break
		}
	}

	if memo != nil {
		// A complete pass forgets pairs that are gone; an interrupted one keeps what it did not reach.
		if err == nil || memo.shared == nil {
			memo.shared = work.shared
		} else {
			maps.Copy(memo.shared, work.shared)
		}
	}

	return summary, err
}

// collect groups candidates by size, algorithm and hash. Counting sizes first keeps files with a unique
// size out of memory.
func collect(
	ctx context.Context,
	records Records,
	roots []string,
	matcher *exclude.Matcher,
) ([][]integrity.Record, error) {
	candidate := func(record *integrity.Record) bool {
		path := string(record.Path)

		return record.Type == integrity.TypeRegular && record.Size >= integrity.MinimumSharedSize &&
			record.Hash != "" && record.Algorithm != "" && pathutil.Within(roots, path) && !matcher.Match(path)
	}

	sizes := make(map[int64]int)

	err := records(ctx, func(record integrity.Record) error {
		if candidate(&record) {
			sizes[record.Size]++
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	groups := make(map[key][]integrity.Record)
	// Names of one inode, hardlinks or bind mounts, already share everything.
	inodes := make(map[[2]uint64]struct{})

	err = records(ctx, func(record integrity.Record) error {
		inode := [2]uint64{record.Device, record.Inode}
		if _, seen := inodes[inode]; seen || sizes[record.Size] < 2 || !candidate(&record) {
			return nil
		}

		inodes[inode] = struct{}{}
		record.ACL, record.Xattrs, record.Target = nil, nil, nil
		group := key{algorithm: record.Algorithm, hash: record.Hash, size: record.Size}
		groups[group] = append(groups[group], record)

		return nil
	})
	if err != nil {
		return nil, err
	}

	result := slices.Collect(maps.Values(groups))
	result = slices.DeleteFunc(result, func(members []integrity.Record) bool { return len(members) == 1 })

	// An interrupted pass has then done the most valuable work; paths order equal sizes reproducibly.
	slices.SortFunc(result, func(first, second []integrity.Record) int {
		return cmp.Or(cmp.Compare(second[0].Size, first[0].Size), slices.Compare(first[0].Path, second[0].Path))
	})

	return result, nil
}

// group makes every member share the extents of the first one that still has its hashed version. Members
// on another filesystem come back and form a group of their own.
func (work *pass) group(ctx context.Context, members []integrity.Record) error {
	for len(members) > 1 {
		source, rest := work.openSource(ctx, members)
		if source == nil {
			break
		}

		leftover, err := work.share(ctx, source, rest)
		resource.Close(source.file)

		if err != nil {
			return err
		}

		members = leftover
	}

	return interrupted(ctx)
}

// A pass can skip every kernel request when files are already shared, missing or low on space.
func interrupted(ctx context.Context) error {
	return fault.Wrap("deduplication cancelled", ctx.Err())
}

// lowOnSpace reports a source whose filesystem has less free space than the pass requires. Every source
// checks again, so a filesystem that fills up during a pass stops sharing from its next group on. Free
// space that cannot be read counts as low, and the failure as an error.
func (work *pass) lowOnSpace(source *member) bool {
	if work.minFree == 0 {
		return false
	}

	descriptor := int(source.file.Fd())

	var stat unix.Statfs_t

	err := unix.Fstatfs(descriptor, &stat)
	if err != nil {
		work.refused(fault.Wrap("check free space", err))

		return true
	}

	// A filesystem that reports no size, such as a tmpfs without a limit, has no free space to keep.
	if stat.Bavail*100 >= unsigned(int64(work.minFree))*stat.Blocks {
		return false
	}

	return work.canShare(descriptor, stat.Type == unix.XFS_SUPER_MAGIC)
}

// Most drivers without sharing reject even a request with no destinations. XFS always
// provides remap_file_range and checks the reflink feature only inside it. Requesting
// one byte at the same offset of the same file reaches that check without sharing data.
func (work *pass) canShare(descriptor int, xfs bool) bool {
	var probe unix.FileDedupeRange
	if xfs {
		probe.Src_length = 1
		probe.Info = make([]unix.FileDedupeRangeInfo, 1)
		probe.Info[0].Dest_fd = int64(descriptor)
	}

	err := work.ioctl(descriptor, &probe)
	if !xfs {
		return !cannotShare(err)
	}

	// Overlap, permission and alignment errors are inconclusive. Keep the low-space guard.
	return !errors.Is(err, unix.EOPNOTSUPP) && probe.Info[0].Status != -int32(unix.EOPNOTSUPP)
}

// skip leaves the members on the source's filesystem unshared and returns those elsewhere, which form a
// group of their own. Pairs already sharing stay known.
func (work *pass) skip(
	ctx context.Context, source *member, rest []integrity.Record,
) ([]integrity.Record, error) {
	var otherDevice, leftover []integrity.Record

	for _, record := range rest {
		err := interrupted(ctx)
		if err != nil {
			return nil, err
		}

		switch {
		case work.knownPair(source, &record):
		case record.Device != source.record.Device:
			otherDevice = append(otherDevice, record)
		default:
			work.summary.LowSpace++
		}
	}

	for batch := range slices.Chunk(otherDevice, batchFiles) {
		moved, err := work.skipDevices(ctx, source, batch)
		if err != nil {
			return nil, err
		}

		leftover = append(leftover, moved...)
	}

	return leftover, nil
}

// skipDevices returns the members of batch on another filesystem. Each btrfs subvolume has a device of its own,
// so only the kernel can tell: it compares the filesystems even for a request without length, which shares nothing.
func (work *pass) skipDevices(
	ctx context.Context, source *member, batch []integrity.Record,
) ([]integrity.Record, error) {
	targets := work.openTargets(source, batch)
	statuses, whole, _, err := work.ask(ctx, source, targets, 0, 0)

	for _, target := range targets {
		resource.Close(target.file)
	}

	var leftover []integrity.Record

	for index, status := range statuses {
		if elsewhere(source, targets[index], status, whole) {
			leftover = append(leftover, targets[index].record)
		} else {
			work.summary.LowSpace++
		}
	}

	return leftover, err
}

// knownPair counts a destination the memo knows already shares the source's extents, and keeps it known.
func (work *pass) knownPair(source *member, record *integrity.Record) bool {
	shared := pair{source: versionOf(&source.record), destination: versionOf(record)}
	if _, known := work.known[shared]; !known {
		return false
	}

	work.summary.Known++
	work.shared[shared] = struct{}{}

	return true
}

func (work *pass) openSource(ctx context.Context, members []integrity.Record) (*member, []integrity.Record) {
	for index, record := range members {
		if ctx.Err() != nil {
			break
		}

		file, err := integrity.OpenVersion(record)
		if err == nil {
			return &member{file: file, record: record}, members[index+1:]
		}

		work.refused(err)
	}

	return nil, nil
}

// A layout mismatch is specific to a pair. Keep the source for later batches
// and collect stable refusals across batches so they can share with one another.
type retries struct {
	other  []integrity.Record
	layout []integrity.Record
}

func (work *pass) share(ctx context.Context, source *member, rest []integrity.Record) ([]integrity.Record, error) {
	if work.lowOnSpace(source) {
		return work.skip(ctx, source, rest)
	}

	var retry retries

	blamed := false

	for batch := range slices.Chunk(rest, batchFiles) {
		err := interrupted(ctx)
		if err != nil {
			return nil, err
		}

		// A source at fault is so for the later batches too: counted once, their members regroup without it.
		if blamed {
			retry.other = append(retry.other, batch...)

			continue
		}

		targets := work.openTargets(source, batch)
		atFault, err := work.dedupe(ctx, source, targets, &retry)

		for _, target := range targets {
			resource.Close(target.file)
		}

		if err != nil {
			return nil, err
		}

		blamed = atFault
	}

	if len(retry.layout) > 0 {
		// One member becomes the source of the next group rather than a shared destination.
		work.summary.Unsupported++
	}

	return append(retry.layout, retry.other...), nil
}

func (work *pass) openTargets(source *member, batch []integrity.Record) []*member {
	targets := make([]*member, 0, len(batch))

	for _, record := range batch {
		if work.knownPair(source, &record) {
			continue
		}

		file, err := integrity.OpenVersion(record)
		if err != nil {
			work.refused(err)

			continue
		}

		targets = append(targets, &member{file: file, record: record})
	}

	return targets
}

// dedupe shares the source's extents chunk by chunk and reports whether the source was at fault.
func (work *pass) dedupe(ctx context.Context, source *member, targets []*member, retry *retries) (bool, error) {
	active := targets
	size := source.record.Size

	for offset := int64(0); offset < size && len(active) > 0; {
		length := min(chunkBytes, size-offset)

		statuses, whole, shared, err := work.ask(ctx, source, active, offset, length)
		if err != nil {
			return false, err
		}

		if work.sourceAtFault(source, statuses) {
			for _, target := range active {
				retry.other = append(retry.other, target.record)
			}

			return true, nil
		}

		var remaining []*member

		for index, target := range active {
			status := statuses[index]

			switch {
			case status == nil:
				remaining = append(remaining, target)
			case elsewhere(source, target, status, whole):
				retry.other = append(retry.other, target.record)
			default:
				work.refusedTarget(target, status, retry)
			}
		}

		active = remaining
		// A filesystem may shorten successful ranges. Advance only through the prefix every
		// remaining target confirmed; repeating another target's longer prefix is harmless.
		offset += shared
	}

	work.completed(source, active)

	return false, nil
}

// Only targets that confirmed every byte remain active. A manual pass keeps no pairs.
func (work *pass) completed(source *member, active []*member) {
	work.summary.Files += len(active)
	work.summary.Bytes += source.record.Size * int64(len(active))

	if work.shared == nil {
		return
	}

	for _, target := range active {
		work.shared[pair{source: versionOf(&source.record), destination: versionOf(&target.record)}] = struct{}{}
	}
}

// ask requests one chunk for every active target and returns each target's outcome, and whether the
// kernel refused the request as a whole, whose error is then every target's outcome. Shared is the
// common completed prefix of the successful destinations, never just the requested length.
func (work *pass) ask(
	ctx context.Context, source *member, active []*member, offset, length int64,
) ([]error, bool, int64, error) {
	var request unix.FileDedupeRange

	request.Src_offset, request.Src_length = unsigned(offset), unsigned(length)
	request.Info = make([]unix.FileDedupeRangeInfo, len(active))

	for index, target := range active {
		request.Info[index].Dest_fd = int64(int(target.file.Fd()))
		request.Info[index].Dest_offset = unsigned(offset)
	}

	err := work.scanner.Do(ctx, func() error {
		stop := interrupted(ctx)
		if stop != nil {
			return stop
		}

		return fault.Wrap("deduplicate", work.ioctl(int(source.file.Fd()), &request))
	})

	stop := interrupted(ctx)
	if stop != nil {
		return nil, false, 0, stop
	}

	shared := length

	statuses := make([]error, len(active))
	for index := range active {
		statuses[index] = err
		if err == nil {
			var completed int64

			completed, statuses[index] = rangeStatus(request.Info[index], length)
			if statuses[index] == nil {
				shared = min(shared, completed)
			}
		}
	}

	return statuses, err != nil, shared, nil
}

// sourceAtFault counts the source, once, when the request failed because of it: it changed since it was
// hashed, or several targets all differ from it. Blaming the targets would keep them from sharing
// with each other, on every pass while that source sorts first in its group.
func (work *pass) sourceAtFault(source *member, statuses []error) bool {
	// A source can change between the kernel's initial size check and a destination comparison.
	if !slices.ContainsFunc(statuses, func(status error) bool { return status != nil }) {
		return false
	}

	if errors.Is(integrity.CheckVersion(source.file, source.record), integrity.ErrUnstable) {
		work.summary.Changed++

		return true
	}

	differ := !slices.ContainsFunc(statuses, func(status error) bool { return !errors.Is(status, errDiffers) })
	if len(statuses) > 1 && differ {
		work.summary.Differs++

		return true
	}

	return false
}

// elsewhere reports a target that another source may still share with: one the kernel found on another
// filesystem, or one on another device when the whole request was refused, as the kernel does when the
// source's own filesystem cannot share.
func elsewhere(source, target *member, status error, whole bool) bool {
	return errors.Is(status, unix.EXDEV) ||
		whole && cannotShare(status) && target.record.Device != source.record.Device
}

// refusedTarget counts a refused target as changed when it no longer has its hashed version: the kernel
// refuses a file truncated after opening as it refuses one it cannot share.
func (work *pass) refusedTarget(target *member, err error, retry *retries) {
	changed := integrity.CheckVersion(target.file, target.record)
	if errors.Is(changed, integrity.ErrUnstable) {
		err = changed
	} else if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ETXTBSY) {
		retry.layout = append(retry.layout, target.record)

		return
	}

	work.refused(err)
}

// errDiffers reports bytes that differ although sizes and hashes matched: a changed file or a collision.
var errDiffers = errors.New("contents differ")

func rangeStatus(info unix.FileDedupeRangeInfo, length int64) (int64, error) {
	switch info.Status {
	case unix.FILE_DEDUPE_RANGE_SAME:
		if info.Bytes_deduped == 0 || info.Bytes_deduped > chunkBytes || info.Bytes_deduped > unsigned(length) {
			return 0, fault.New("invalid deduplication progress")
		}

		return int64(info.Bytes_deduped), nil
	case unix.FILE_DEDUPE_RANGE_DIFFERS:
		return 0, errDiffers
	default:
		// The kernel reports a destination's failure as a negated errno.
		return 0, fault.Wrap("deduplicate destination", unix.Errno(-info.Status)) //nolint:gosec // -status is an errno.
	}
}

// refused counts a file the pass could not share: changed since hashing, on a filesystem or with a
// layout that cannot share extents, or a failure the operator should look at.
func (work *pass) refused(err error) {
	var errno unix.Errno

	switch {
	case errors.Is(err, errDiffers):
		work.summary.Differs++
	case errors.Is(err, integrity.ErrUnstable):
		work.summary.Changed++
	case cannotShare(err):
		work.summary.Unsupported++
	case errors.As(err, &errno):
		work.summary.Errors[unix.ErrnoName(errno)]++
	default:
		work.summary.Errors["other"]++
	}
}

// cannotShare reports a refusal that only says these files cannot share extents: no reflink support, a
// pair the filesystem refuses (btrfs nodatasum, XFS realtime), a swap file, or a kernel without the ioctl.
func cannotShare(err error) bool {
	return errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ETXTBSY) ||
		errors.Is(err, unix.ENOTTY)
}

// unsigned converts sizes and offsets to the kernel's types.
func unsigned(value int64) uint64 {
	return uint64(value) //nolint:gosec // Callers pass sizes and offsets, never negative.
}
