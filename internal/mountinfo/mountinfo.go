// Package mountinfo adapts moby's parser into fsledger mount boundaries.
package mountinfo

import (
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/pathutil"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/resource"

	native "github.com/moby/sys/mountinfo"
)

// tablePath lists the mounts of the daemon's namespace, as Read parses them and Changes follows them.
const tablePath = "/proc/self/mountinfo"

// Mount describes a visible filesystem in the daemon's mount namespace.
type Mount struct {
	Point  string `json:"point"`
	Type   string `json:"type"`
	Device string `json:"device"`
	// Source is the mount's origin (a device, server:/export or a share tag), Root the directory of its
	// filesystem it shows, and Parent the ID of the mount it sits on. UserID is the user_id superblock option
	// FUSE sets to the user who mounted it, "" without one.
	Source string `json:"-"`
	Root   string `json:"-"`
	UserID string `json:"-"`
	ID     int    `json:"id"`
	Parent int    `json:"-"`
}

// Read reads /proc/self/mountinfo directly, without external commands.
func Read() ([]Mount, error) {
	file, err := os.Open(tablePath)
	if err != nil {
		return nil, fault.Wrap("read mount table", err)
	}
	defer resource.Close(file)

	return Parse(file)
}

// Parse delegates escaping and kernel grammar to the maintained parser.
func Parse(reader io.Reader) ([]Mount, error) {
	entries, err := native.GetMountsFromReader(reader, nil)
	if err != nil {
		return nil, fmt.Errorf("parse mountinfo: %w", err)
	}

	result := make([]Mount, 0, len(entries))
	for _, entry := range entries {
		result = append(
			result,
			Mount{
				Point:  entry.Mountpoint,
				Type:   entry.FSType,
				Device: fmt.Sprintf("%d:%d", entry.Major, entry.Minor),
				Source: entry.Source,
				Root:   entry.Root,
				UserID: superOption(entry.VFSOptions, "user_id"),
				ID:     entry.ID,
				Parent: entry.Parent,
			},
		)
	}

	return reachable(result), nil
}

// reachable leaves out the mounts that no path leads to any more, although the kernel lists them: one whose
// parent mount later got another at a directory above its mount point, and whatever is mounted on it.
func reachable(table []Mount) []Mount {
	mounts := make(map[int]Mount, len(table))
	points := make(map[int]map[string]struct{})

	for _, mount := range table {
		mounts[mount.ID] = mount

		// The top of the mount tree is its own parent and hides nothing.
		if mount.Parent == mount.ID {
			continue
		}

		if points[mount.Parent] == nil {
			points[mount.Parent] = make(map[string]struct{})
		}

		points[mount.Parent][mount.Point] = struct{}{}
	}

	return slices.DeleteFunc(table, func(mount Mount) bool {
		// Bounded by the table: entries read while it changes could name each other as parents.
		for range table {
			if pathutil.HasAncestor(points[mount.Parent], mount.Point) {
				return true
			}

			parent, listed := mounts[mount.Parent]
			if !listed || parent.ID == mount.ID {
				return false
			}

			mount = parent
		}

		return false
	})
}

// superOption returns the value of a superblock option, "" without it.
func superOption(options, name string) string {
	for option := range strings.SplitSeq(options, ",") {
		value, found := strings.CutPrefix(option, name+"=")
		if found {
			return value
		}
	}

	return ""
}

// Resolve returns the deepest containing mount and all nested mount points.
func Resolve(path string, mounts []Mount) []Mount {
	var (
		base   Mount
		nested []Mount
	)

	for _, mount := range mounts {
		// The kernel can list the upper mount first after a move. Only ties need a stack lookup.
		if pathutil.Contains(mount.Point, path) && (len(mount.Point) > len(base.Point) ||
			mount.Point == base.Point && !covered(mount, mounts)) {
			base = mount
		}

		if mount.Point != path && pathutil.Contains(path, mount.Point) {
			nested = append(nested, mount)
		}
	}

	slices.SortFunc(nested, func(a, b Mount) int { return cmp.Compare(a.Point, b.Point) })

	if base.Point != "" {
		return append([]Mount{base}, nested...)
	}

	return nested
}

// Boundary is one filesystem a watched root spans: the path watched on it, its mount, and the mount points
// nested below that path, which are boundaries of their own.
type Boundary struct {
	Path   string
	Nested []string
	Mount  Mount
}

// Boundaries splits root at the mount points it holds, leaving out the excluded ones and the mounts hidden by
// another at the same point. A root in no mount table is one boundary of unknown type.
func Boundaries(root string, mounts []Mount, excluded func(string) bool) []Boundary {
	resolved := Resolve(root, mounts)
	if len(resolved) == 0 {
		resolved = []Mount{{Point: root, Type: event.Unknown}}
	}

	boundaries := make([]Boundary, 0, len(resolved))

	for index, mount := range resolved {
		if index > 0 && covered(mount, resolved) {
			continue
		}

		path := root
		if index > 0 {
			path = mount.Point
		}

		if !excluded(path) {
			boundaries = append(boundaries, Boundary{Path: path, Nested: Nested(path, resolved), Mount: mount})
		}
	}

	return boundaries
}

// Nested lists the mount points below path among its boundaries. Each has a watcher of its own, so the
// walk of path leaves them out.
func Nested(path string, boundaries []Mount) []string {
	var nested []string

	for _, mount := range boundaries {
		if mount.Point != path && pathutil.Contains(path, mount.Point) {
			nested = append(nested, mount.Point)
		}
	}

	return nested
}

// Remote marks filesystems where other clients' changes may be invisible locally:
// network and cluster filesystems, host shares, and FUSE (fuse.<subtype>), whose
// daemon may serve remote storage such as GlusterFS or sshfs.
func (m Mount) Remote() bool {
	return strings.HasPrefix(m.Type, "nfs") || strings.HasPrefix(m.Type, "fuse") || m.Type == "cifs" ||
		m.Type == "smb3" ||
		m.Type == "ceph" ||
		m.Type == "cephfs" ||
		m.Type == "9p" ||
		m.Type == "virtiofs" ||
		m.Type == "afs" ||
		m.Type == "gfs2" ||
		m.Type == "ocfs2" ||
		m.Type == "lustre"
}
