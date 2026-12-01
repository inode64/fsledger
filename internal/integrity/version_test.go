package integrity_test

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

// hashedFile writes a file below its own parent directory and returns its path and observed record.
func hashedFile(t *testing.T) (string, integrity.Record) {
	t.Helper()

	file := filepath.Join(t.TempDir(), "parent", "file")

	err := os.Mkdir(filepath.Dir(file), 0o700)
	if err == nil {
		err = os.WriteFile(file, []byte("content"), 0o600)
	}

	if err != nil {
		t.Fatal(err)
	}

	record, err := integrity.NewScanner(1, 1).Observe(t.Context(), file, "sha256", true, nil)
	if err != nil {
		t.Fatal(err)
	}

	return file, record
}

func TestOpenVersionOpensTheHashedVersion(t *testing.T) {
	t.Parallel()

	_, record := hashedFile(t)

	opened, err := integrity.OpenVersion(record)
	if err != nil {
		t.Fatal(err)
	}

	defer resource.Close(opened)

	data, err := io.ReadAll(opened)
	if err != nil || string(data) != "content" {
		t.Fatalf("read %q: %v", data, err)
	}
}

func TestOpenVersionRefusesOtherVersions(t *testing.T) {
	t.Parallel()

	for name, change := range map[string]func(file string) error{
		"rewritten": func(file string) error { return os.Chtimes(file, time.Time{}, time.Unix(1, 0)) },
		"removed":   os.Remove,
		"symlink": func(file string) error {
			return errors.Join(os.Remove(file), os.Symlink("/etc/hostname", file))
		},
		"fifo": func(file string) error { return errors.Join(os.Remove(file), unix.Mkfifo(file, 0o600)) },
		"parent symlink": func(file string) error {
			parent := filepath.Dir(file)
			moved := filepath.Join(filepath.Dir(parent), "moved")

			return errors.Join(os.Rename(parent, moved), os.Symlink(moved, parent))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			file, record := hashedFile(t)

			err := change(file)
			if err != nil {
				t.Fatal(err)
			}

			_, err = integrity.OpenVersion(record)
			if !errors.Is(err, integrity.ErrUnstable) {
				t.Fatal("opened another version:", err)
			}
		})
	}
}
