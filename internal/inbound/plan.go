// Package inbound applies explicitly enabled incoming Git changes to source paths.
package inbound

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/pathutil"
	"github.com/inode64/fsledger/internal/resource"
)

// ErrConflict means the incoming operation cannot safely overwrite current sources.
var ErrConflict = errors.New("incoming synchronization conflict")

const (
	absent     = "000000"
	regular    = "100644"
	executable = "100755"
	symlink    = "120000"
	maxChanges = 4096
)

// Objects exposes only immutable blob reads; Git and its subprocesses stay in their adapter.
type Objects interface {
	ReadBlob(ctx context.Context, identifier string) ([]byte, error)
}

// Version identifies one immutable Git entry, or its absence.
type Version struct {
	Mode   string `json:"mode"`
	Object string `json:"object"`
}

// Change retains raw Linux filename bytes when persisted as JSON.
type Change struct {
	Before Version `json:"before"`
	After  Version `json:"after"`
	Path   []byte  `json:"path"`
}

// Root pins an existing directory (or a file source's parent) across recovery.
type Root struct {
	Path   []byte `json:"path"`
	Anchor []byte `json:"anchor"`
	Device uint64 `json:"device"`
	Inode  uint64 `json:"inode"`
	Mount  uint64 `json:"mount"`
	// Older journals and kernels use the reusable mount ID; recovery must request the same kind.
	UniqueMount bool `json:"unique_mount,omitempty"`
}

// Plan is a durable journal of identities and progress, never file contents.
type Plan struct {
	ID       string   `json:"id"`
	Base     string   `json:"base"`
	Target   string   `json:"target"`
	Policy   string   `json:"policy"`
	Conflict string   `json:"conflict,omitempty"`
	Roots    []Root   `json:"roots"`
	Changes  []Change `json:"changes"`
	Done     int      `json:"done"`
}

// Prepare validates the entire change set before the first source mutation.
func Prepare(ctx context.Context, objects Objects, roots []string, matcher *exclude.Matcher,
	base, target, policy string, differences map[string]string,
) (*Plan, error) {
	if len(differences) > maxChanges {
		return nil, conflict("incoming commit exceeds 4096 changed paths")
	}

	plan := &Plan{
		ID: rand.Text(), Base: base, Target: target, Policy: policy,
		Conflict: "", Roots: nil, Changes: nil, Done: 0,
	}

	for _, path := range roots {
		root, err := pinRoot(path)
		if err != nil {
			return nil, err
		}

		plan.Roots = append(plan.Roots, root)
	}

	for path, header := range differences {
		change, err := parseChange(path, header)
		if err != nil {
			return nil, err
		}

		if !pathutil.Within(roots, path) || matcher.Match(path) {
			return nil, conflict("incoming path is outside selected sources: " + path)
		}

		plan.Changes = append(plan.Changes, change)
	}

	// Writes precede deletions; type changes involving directories fail preflight.
	slices.SortFunc(plan.Changes, compareChanges)

	for _, change := range plan.Changes {
		err := preflight(ctx, objects, change)
		if err != nil {
			return nil, pathError(err)
		}
	}

	return plan, nil
}

func parseChange(path, header string) (Change, error) {
	const fieldsPerChange = 5

	fields := strings.Fields(header)
	if len(fields) != fieldsPerChange || !pathutil.ValidAbsolute(path) || path == "/" {
		return Change{}, conflict("invalid incoming tree change")
	}

	before, after := strings.TrimPrefix(fields[0], ":"), fields[1]
	for _, mode := range []string{before, after} {
		if mode != absent && mode != regular && mode != executable && mode != symlink {
			return Change{}, conflict("unsupported incoming Git entry type: " + path)
		}
	}

	return Change{
		Path: []byte(path), Before: Version{Mode: before, Object: fields[2]},
		After: Version{Mode: after, Object: fields[3]},
	}, nil
}

func compareChanges(first, second Change) int {
	if (first.After.Mode == absent) != (second.After.Mode == absent) {
		if first.After.Mode == absent {
			return 1
		}

		return -1
	}

	return bytes.Compare(first.Path, second.Path)
}

func pinRoot(path string) (Root, error) {
	return inspectRoot(path, unix.STATX_MNT_ID|unix.STATX_MNT_ID_UNIQUE)
}

func inspectRoot(path string, mountMask uint32) (Root, error) {
	stat, err := integrity.LstatAnchored(path, "inspect incoming destination")
	if err != nil {
		return Root{}, err
	}

	anchor := path
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		anchor = filepath.Dir(path)
	}

	parent, name, err := integrity.OpenParent(anchor)
	if err != nil {
		return Root{}, err
	}
	defer resource.FD(parent)

	root, err := identify(parent, name, unix.AT_SYMLINK_NOFOLLOW, mountMask)
	root.Path, root.Anchor = []byte(path), []byte(anchor)

	return root, fault.Wrap("inspect "+path, err)
}

// identify reads what tells a pinned directory from a replacement and from the same directory on another mount.
func identify(directory int, name string, flags int, mountMask uint32) (Root, error) {
	var info unix.Statx_t

	err := integrity.Statx(directory, name, flags, unix.STATX_INO|int(mountMask), &info)
	if err != nil || info.Mask&mountMask == 0 {
		return Root{}, conflict("incoming synchronization requires filesystem mount identity")
	}

	return Root{
		Path: nil, Anchor: nil,
		Device: unix.Mkdev(info.Dev_major, info.Dev_minor), Inode: info.Ino, Mount: info.Mnt_id,
		UniqueMount: info.Mask&unix.STATX_MNT_ID_UNIQUE != 0,
	}, nil
}

func (root Root) sameDirectory(other Root) bool {
	return root.Device == other.Device && root.Inode == other.Inode && root.Mount == other.Mount
}

func (root Root) mountMask() uint32 {
	if root.UniqueMount {
		return unix.STATX_MNT_ID_UNIQUE
	}

	return unix.STATX_MNT_ID
}

// CheckRoots rejects disappeared, replaced or remounted write destinations.
func (plan *Plan) CheckRoots() error {
	for _, expected := range plan.Roots {
		actual, err := inspectRoot(string(expected.Anchor), expected.mountMask())
		if err != nil {
			return err
		}

		if !expected.sameDirectory(actual) {
			return conflict("incoming destination identity changed: " + string(expected.Path))
		}
	}

	return nil
}

func conflict(message string) error { return fmt.Errorf("%w: %s", ErrConflict, message) }
