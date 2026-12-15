package cli

import (
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/daemon"
	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/resource"
)

const (
	statusStaleAfter = 5 * time.Second
	statusMissing    = "no status snapshot: daemon not running or repository not started yet"
)

// missingStatus stands in for an absent snapshot so the output keeps one JSON object per repository.
type missingStatus struct {
	Repository string   `json:"repository"`
	Type       string   `json:"type"`
	Warnings   []string `json:"warnings"`
	Running    bool     `json:"running"`
}

func printStatus(stdout io.Writer, cfg *config.Config) error {
	// Keep the snapshot format but stream each file. A failed decode discards the partial state.
	options := jsonv2.JoinOptions(json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))
	encoder := jsontext.NewEncoder(stdout, options, jsontext.WithIndent("  "))

	for _, name := range cfg.Names() {
		state, err := readStatus(filepath.Join(cfg.Runtime, name+".json"), options)

		var output any = state

		switch {
		case errors.Is(err, fs.ErrNotExist):
			// A missing snapshot after reboot must not hide the other repositories.
			output = missingStatus{
				Repository: name, Type: cfg.Repositories[name].Type, Warnings: []string{statusMissing}, Running: false,
			}
		case err != nil:
			return fmt.Errorf("status unavailable for %s: %w", name, err)
		}

		err = jsonv2.MarshalEncode(encoder, output)
		if err != nil {
			return fault.Wrap("write status", err)
		}
	}

	return nil
}

func readStatus(path string, options jsonv2.Options) (*daemon.Status, error) {
	//nolint:gosec // The path is the configured runtime directory and a configured repository name.
	file, err := os.Open(path)
	if err != nil {
		return nil, fault.Wrap("open status", err)
	}
	defer resource.Close(file)

	info, err := file.Stat()
	if err != nil {
		return nil, fault.Wrap("inspect status", err)
	}

	var state daemon.Status

	err = jsonv2.UnmarshalRead(file, &state, options)
	if err != nil {
		return nil, fault.Wrap("decode status", err)
	}

	// The daemon refreshes the file's time while a long operation delays its content.
	switch {
	case time.Since(info.ModTime()) > statusStaleAfter:
		state.Running = false
		state.Warnings = append(state.Warnings, "status snapshot is stale; daemon may be stopped")
	case time.Since(state.Updated) > statusStaleAfter:
		state.Warnings = append(state.Warnings, "repository busy; status content dates from "+
			state.Updated.Format(time.RFC3339))
	}

	return &state, nil
}
