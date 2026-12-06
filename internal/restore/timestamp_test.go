package restore_test

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/restore"
)

func TestApplyNewerAfterEarlierRestore(t *testing.T) {
	t.Parallel()

	for kind, archivedEntry := range map[string]func(string, string) entry{"file": file, "symlink": symlink} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			destination := filepath.Join(t.TempDir(), configName)
			request := options(restore.Newer, destination, io.Discard)
			request.Prefix = prefix + "/" + configName

			for _, version := range []struct {
				when     time.Time
				body     string
				restored int
				skipped  int
			}{
				{when: committed, body: "first", restored: 1, skipped: 0},
				{when: committed.Add(time.Hour), body: "second", restored: 1, skipped: 0},
				{when: committed.Add(time.Hour), body: "second", restored: 0, skipped: 1},
			} {
				request.Committed = version.when
				archived := archivedEntry(request.Prefix, version.body)

				summary, err := restore.Apply(t.Context(), buildTarAt(t, version.when, archived), request)
				if err != nil ||
					summary != (restore.Summary{Restored: version.restored, Skipped: version.skipped, Failed: 0}) {
					t.Fatal("newer snapshot was not restored", summary, err)
				}

				info, err := os.Lstat(destination)
				if err != nil || !info.ModTime().Equal(version.when) {
					t.Fatal("restored entry does not carry the snapshot time", info, err)
				}
			}
		})
	}
}
