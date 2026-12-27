package integrity

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
)

func TestScopedScanGuardsConfiguredRootsOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	child := filepath.Join(root, "child")

	err := os.Mkdir(child, 0o700)
	if err != nil {
		t.Fatal(err)
	}

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(1, 2)

	visit := func(Record) error { return nil }

	err = scanner.ScanPaths(t.Context(), []string{root}, []string{child}, matcher, "sha256", false, true, visit, nil)
	if err != nil {
		t.Fatal(err)
	}

	err = os.Remove(child)
	if err != nil {
		t.Fatal(err)
	}

	err = scanner.ScanPaths(t.Context(), []string{root}, []string{child}, matcher, "sha256", false, true, visit, nil)
	if err != nil {
		t.Fatal("temporary directory was pinned as a configured root", err)
	}

	err = os.Remove(root)
	if err != nil {
		t.Fatal(err)
	}

	err = scanner.ScanPaths(t.Context(), []string{root}, []string{child}, matcher, "sha256", false, true, visit, nil)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatal("missing configured root accepted", err)
	}
}

// A requested directory whose parent was replaced since its event is gone, as Observe reports it: a symlink
// there is not followed. A configured root lost that way still stops the scan.
func TestScopedScanSkipsDirectoryBelowReplacedParent(t *testing.T) {
	t.Parallel()

	for kind, replace := range parentReplacements() {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			_, parent := replacedParent(t, replace)
			root, child := filepath.Dir(parent), filepath.Join(parent, "directory")

			matcher, err := exclude.New()
			if err != nil {
				t.Fatal(err)
			}

			scanner := NewScanner(1, 2)
			visit := func(record Record) error { return fault.New("visited " + string(record.Path)) }

			err = scanner.ScanPaths(
				t.Context(), []string{root}, []string{child}, matcher, "sha256", false, true, visit, nil,
			)
			if err != nil {
				t.Fatal("directory gone with its parent failed the scan:", err)
			}

			err = scanner.ScanPaths(t.Context(), []string{child}, nil, matcher, "sha256", false, true, visit, nil)
			if !errors.Is(err, ErrUnavailable) {
				t.Fatal("configured root below a replaced parent accepted:", err)
			}
		})
	}
}

func TestScopedScanRejectsEscapes(t *testing.T) {
	t.Parallel()

	root, outside := t.TempDir(), t.TempDir()

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	scanner := NewScanner(1, 2)

	for _, path := range []string{outside, root + "other", root + "/../escape"} {
		visited := false

		err = scanner.ScanPaths(
			t.Context(),
			[]string{root},
			[]string{path},
			matcher,
			"sha256",
			false,
			true,
			func(Record) error {
				visited = true

				return nil
			}, nil,
		)
		if err == nil || visited {
			t.Fatalf("unsafe scoped path accepted: %s: %v", path, err)
		}
	}
}

func TestScopedScanPreservesSourceNamesAndTemporaryFiles(t *testing.T) {
	t.Parallel()
	root := t.TempDir()

	names := []string{"normal", "invalid-\xff", "e\u0301.txt", ".syncthing.probe.tmp"}
	for _, name := range names {
		err := os.WriteFile(filepath.Join(root, name), []byte("fixture"), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	matcher, err := exclude.New()
	if err != nil {
		t.Fatal(err)
	}

	observed := make(map[string]bool)

	err = NewScanner(1, 2).ScanPaths(t.Context(), []string{root}, []string{root}, matcher, "sha256", true, true,
		func(record Record) error {
			observed[filepath.Base(string(record.Path))] = true

			return nil
		}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range names {
		//nolint:gosec // Names are fixed fixtures inside the private test directory.
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(data) != "fixture" || !observed[name] {
			t.Fatalf("source changed or omitted: %q: %v", name, err)
		}
	}
}
