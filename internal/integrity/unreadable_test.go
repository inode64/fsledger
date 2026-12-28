package integrity_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/integrity"
)

// One unreadable entry fails the whole scan, so the alert has to say which one it is.
func TestScanNamesTheEntryItCannotRead(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("permission denial requires an unprivileged user")
	}

	for name, create := range map[string]func(string) error{
		"file":      func(path string) error { return os.WriteFile(path, nil, 0) },
		"directory": func(path string) error { return os.Mkdir(path, 0) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			path := filepath.Join(root, "unreadable")

			matcher, err := exclude.New()
			if err != nil {
				t.Fatal(err)
			}

			err = create(path)
			if err != nil {
				t.Fatal(err)
			}

			err = integrity.NewScanner(1, 1).ScanPaths(t.Context(), []string{root}, nil, matcher, "sha256", true, false,
				func(integrity.Record) error { return nil }, nil)
			if !errors.Is(err, os.ErrPermission) || !strings.Contains(err.Error(), path) {
				t.Fatalf("scan does not name %s: %v", path, err)
			}
		})
	}
}
