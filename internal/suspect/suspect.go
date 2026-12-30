// Package suspect looks for traces of malicious code in files that a PHP web server runs or obeys. Its
// rules are heuristics: a finding asks for a review, and no finding does not prove that a file is clean.
package suspect

import (
	"errors"
	"io"
	"strconv"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/resource"
)

// MaxBytes bounds the content read from one file. Larger code is reported instead of being taken as clean:
// padding a file is a known way to get past scanners.
const MaxBytes = 8 << 20

// LevelHigh marks what ordinary code does not do, LevelLow what some legitimate plugins also contain.
const (
	LevelHigh = "high"
	LevelLow  = "low"
)

// Finding is one trace in one file. It names the rule and the line but never quotes the file, whose content
// may hold credentials and would make mail filters reject the alert.
type Finding struct {
	Rule  string `json:"rule"`
	Level string `json:"level"`
	Line  int    `json:"line,omitzero"`
}

// String describes the finding in the language of the built-in alerts. Queued findings survive an update, so
// a rule this version does not know is shown by its name.
func (finding Finding) String() string {
	text, known := descriptions[finding.Rule]
	if !known {
		text = finding.Rule
	}

	level := "baja"
	if finding.Level == LevelHigh {
		level = "alta"
	}

	text = "sospecha " + level + ": " + text
	if finding.Line > 0 {
		text += ", línea " + strconv.Itoa(finding.Line)
	}

	return text
}

// File inspects what path holds now, which may be newer than the observed version: skipping a version
// replaced meanwhile would let a later chmod hide the content for good. A path that no longer names a
// regular file yields nothing, because that is another change.
func File(path string) []Finding {
	kind := classify(path)
	if kind == kindOther {
		return nil
	}

	content, err := read(path)

	switch {
	case errors.Is(err, integrity.ErrUnstable):
		return nil
	case err != nil:
		return []Finding{{Rule: ruleUnreadable, Level: LevelLow, Line: 0}}
	case len(content) > MaxBytes:
		if kind == kindImage {
			return nil
		}

		return []Finding{{Rule: ruleTooLarge, Level: LevelLow, Line: 0}}
	}

	return inspect(path, kind, content)
}

// read returns up to one byte more than MaxBytes, which tells a larger file.
func read(path string) ([]byte, error) {
	file, err := integrity.OpenCurrent(path)
	if err != nil {
		return nil, fault.Wrap("open changed file", err)
	}
	defer resource.Close(file)

	content, err := io.ReadAll(io.LimitReader(file, MaxBytes+1))

	return content, fault.Wrap("read changed file", err)
}
