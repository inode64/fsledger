package filter_test

import (
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/filter"
)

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
