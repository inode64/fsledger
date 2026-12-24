package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/resource"
)

const dedupeCommand = "dedupe"

func dedupeRepository(t *testing.T, root string) func(...string) (string, error) {
	t.Helper()

	content := strings.Repeat("x", 256<<10)
	writeFiles(t, root, map[string]string{"source/one": content, "source/two": content})

	return inventoryRepository(t, root,
		"type: dedupe\npaths: ['"+root+"/source']\nwatch: {backend: polling}\n")
}

func TestDedupeScansAndSharesIdenticalFiles(t *testing.T) {
	t.Parallel()

	output, err := dedupeRepository(t, t.TempDir())(dedupeCommand)
	if err != nil {
		t.Fatal(output, err)
	}

	var report struct {
		Dedupe struct {
			Errors      map[string]int `json:"errors"`
			Groups      int            `json:"groups"`
			Files       int            `json:"files"`
			Unsupported int            `json:"unsupported"`
			LowSpace    int            `json:"low_space"`
		} `json:"dedupe"`
		Result struct {
			Changed int `json:"changed"`
		} `json:"result"`
	}

	err = json.Unmarshal([]byte(output), &report)
	if err != nil {
		t.Fatal(err)
	}

	// tmpfs and ext4 refuse to share extents; btrfs and reflink XFS share them, unless less than the
	// default 10% of the filesystem is free.
	if report.Result.Changed == 0 || report.Dedupe.Groups != 1 || len(report.Dedupe.Errors) != 0 ||
		report.Dedupe.Files+report.Dedupe.Unsupported+report.Dedupe.LowSpace != 1 {
		t.Fatalf("report %+v from %s", report, output)
	}
}

// A file another process holds a lease on cannot be read for now. It is left out and named, and the others are shared.
func TestDedupeLeavesUnstableFilesOut(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	invoke := dedupeRepository(t, root)
	leased := filepath.Join(root, "source", "leased")
	writeFiles(t, root, map[string]string{"source/leased": "content"})

	holder, err := unix.Open(leased, unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.FD(holder)

	_, err = unix.FcntlInt(uintptr(holder), unix.F_SETLEASE, unix.F_WRLCK)
	if err != nil {
		t.Skip("temporary filesystem lacks leases:", err)
	}

	output, err := invoke(dedupeCommand)
	if err != nil {
		t.Fatal(output, err)
	}

	var report struct {
		UnstablePaths []string `json:"unstable_paths"`
		Dedupe        struct {
			Groups int `json:"groups"`
		} `json:"dedupe"`
	}

	err = json.Unmarshal([]byte(output), &report)
	if err != nil || report.Dedupe.Groups != 1 || !slices.Equal(report.UnstablePaths, []string{leased}) {
		t.Fatalf("report %+v from %s: %v", report, output, err)
	}
}

func TestDedupeRefusesOtherRepositoryTypes(t *testing.T) {
	t.Parallel()

	for _, kind := range []string{config.RepositoryDB, config.RepositoryGit} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			root := t.TempDir()
			invoke := inventoryRepository(t, root, "type: "+kind+"\npaths: ['"+root+"/source']\n")

			output, err := invoke(dedupeCommand)
			if err == nil || !strings.Contains(err.Error(), "type dedupe") {
				t.Fatal(output, err)
			}

			_, err = os.Lstat(filepath.Join(root, fixtureState))
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal("refused deduplication created repository state:", err)
			}
		})
	}
}

func TestDedupeRefusesWhileTheDaemonHoldsTheRepository(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	invoke := dedupeRepository(t, root)

	directory := filepath.Join(root, fixtureState, fixtureRepository)

	err := os.MkdirAll(directory, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	lock, err := resource.LockDirectory(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer resource.Close(lock)

	output, err := invoke(dedupeCommand)
	if err == nil || !strings.Contains(err.Error(), "in use") {
		t.Fatal(output, err)
	}
}
