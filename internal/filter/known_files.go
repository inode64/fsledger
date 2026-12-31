package filter

import (
	"encoding/hex"
	"slices"
	"strings"

	"github.com/inode64/fsledger/internal/exclude"
	"github.com/inode64/fsledger/internal/fault"
)

// KnownFileModeMask includes the special permission bits but excludes the file type.
const KnownFileModeMask = 0o7777

// KnownFile identifies generated content whose creation or deletion needs no alert.
type KnownFile struct {
	SHA256 string   `yaml:"sha256"`
	Paths  []string `yaml:"paths"`
	Mode   uint32   `yaml:"mode"`
}

type knownFile struct {
	paths *exclude.Matcher
	hash  string
	mode  uint32
}

// KnownFiles matches an explicit path, SHA256 and permission mode together.
type KnownFiles struct{ rules []knownFile }

// CompileKnownFiles rejects incomplete fingerprints and malformed paths.
func CompileKnownFiles(rules []KnownFile) (*KnownFiles, error) {
	result := &KnownFiles{}

	for _, rule := range rules {
		digest, err := hex.DecodeString(rule.SHA256)
		if err != nil || len(digest) != 32 || rule.SHA256 != strings.ToLower(rule.SHA256) ||
			len(rule.Paths) == 0 || rule.Mode > KnownFileModeMask {
			return nil, fault.New("known file requires paths, a lowercase SHA256 digest and a valid permission mode")
		}

		paths, err := exclude.New(rule.Paths...)
		if err != nil {
			return nil, err
		}

		result.rules = append(result.rules, knownFile{paths: paths, hash: rule.SHA256, mode: rule.Mode})
	}

	return result, nil
}

// Match requires complete content evidence; callers restrict it to regular file additions/deletions.
func (matcher *KnownFiles) Match(path, hash string, mode uint32) bool {
	if matcher == nil {
		return false
	}

	return slices.ContainsFunc(matcher.rules, func(rule knownFile) bool {
		return hash == rule.hash && mode == rule.mode && rule.paths.Match(path)
	})
}
