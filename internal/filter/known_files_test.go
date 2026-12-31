package filter_test

import (
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/filter"
)

func TestKnownFilePathsMatchTheFileItself(t *testing.T) {
	t.Parallel()

	const file = "/data/placeholder"

	hash := strings.Repeat("a", 64)
	for _, test := range []struct {
		pattern     string
		file, child bool
	}{
		{file, true, false},
		{"/data/*", true, false},
		{"data/placeholder", true, false},
		{"**/placeholder", true, false},
		{"{/data,/srv}/placeholder", true, false},
		{"/data/", true, true},
		{"/data/**", true, true},
		{"/other/**", false, false},
	} {
		files, err := filter.CompileKnownFiles([]filter.KnownFile{{
			Paths: []string{test.pattern}, SHA256: hash, Mode: 0o644,
		}})
		if err != nil {
			t.Fatal(err)
		}

		for path, want := range map[string]bool{file: test.file, file + "/child": test.child} {
			if got := files.Match(path, hash, 0o644); got != want {
				t.Errorf("pattern %q on %q: matched %v, want %v", test.pattern, path, got, want)
			}
		}
	}
}

func TestKnownFileValidation(t *testing.T) {
	const pattern = "/data/**"

	t.Parallel()

	hash := strings.Repeat("a", 64)
	for _, rule := range []filter.KnownFile{
		{},
		{Paths: []string{pattern}, SHA256: "", Mode: 0o644},
		{Paths: []string{pattern}, SHA256: strings.Repeat("g", 64), Mode: 0o644},
		{Paths: []string{pattern}, SHA256: strings.ToUpper(hash), Mode: 0o644},
		{Paths: nil, SHA256: hash, Mode: 0o644},
		{Paths: []string{"["}, SHA256: hash, Mode: 0o644},
		{Paths: []string{pattern}, SHA256: hash, Mode: 0o100644},
	} {
		_, err := filter.CompileKnownFiles([]filter.KnownFile{rule})
		if err == nil {
			t.Fatal("invalid known file accepted", rule)
		}
	}
}
