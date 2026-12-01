package integrity_test

import (
	"slices"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/integrity"
)

func TestBackdatingRequiresTheSameFileIdentity(t *testing.T) {
	t.Parallel()

	before := fieldRecord()
	before.Device, before.Inode = 1, 2

	for _, identity := range []struct {
		name          string
		device, inode uint64
	}{
		{"replacement", before.Device, before.Inode + 1},
		{"another filesystem", before.Device + 1, before.Inode},
	} {
		t.Run(identity.name, func(t *testing.T) {
			t.Parallel()

			after := before
			after.Device, after.Inode = identity.device, identity.inode
			after.Mtime -= int64(2 * time.Hour)

			if fields := integrity.Differences(before, after, config.Integrity{}); len(fields) != 0 {
				t.Fatalf("replacement with equal birth time reported as a change: %v", fields)
			}

			after.Hash = "b"

			fields := integrity.Differences(before, after, config.Integrity{})
			if !slices.Equal(fields, []string{integrity.FieldHash}) {
				t.Fatalf("replacement content change must still be reported: %v", fields)
			}
		})
	}
}
