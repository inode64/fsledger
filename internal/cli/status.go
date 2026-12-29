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
	// Keep the snapshot format but stream each file.
	encoder := jsontext.NewEncoder(stdout, json.DefaultOptionsV1(), jsontext.WithIndent("  "))

	for _, name := range cfg.Names() {
		state, err := repositoryStatus(cfg, name)
		if err != nil {
			return err
		}

		err = jsonv2.MarshalEncode(encoder, state)
		if err != nil {
			return fault.Wrap("write status", err)
		}
	}

	return nil
}

// repositoryStatus returns the snapshot of a repository, or what stands for a missing one: after a reboot it must
// not hide the other repositories.
func repositoryStatus(cfg *config.Config, name string) (any, error) {
	state, err := readStatus(cfg, name)

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return missingStatus{
			Repository: name, Type: cfg.Repositories[name].Type, Warnings: []string{statusMissing}, Running: false,
		}, nil
	case err != nil:
		return nil, fmt.Errorf("status unavailable for %s: %w", name, err)
	default:
		return state, nil
	}
}

// readStatus returns the snapshot of a repository; a failed decode discards the partial state.
func readStatus(cfg *config.Config, name string) (*daemon.Status, error) {
	//nolint:gosec // The path is the configured runtime directory and a configured repository name.
	file, err := os.Open(filepath.Join(cfg.Runtime, name+".json"))
	if err != nil {
		return nil, fault.Wrap("open status", err)
	}
	defer resource.Close(file)

	info, err := file.Stat()
	if err != nil {
		return nil, fault.Wrap("inspect status", err)
	}

	var state daemon.Status

	err = jsonv2.UnmarshalRead(file, &state, json.DefaultOptionsV1(), json.ReportErrorsWithLegacySemantics(false))
	if err != nil {
		return nil, fault.Wrap("decode status", err)
	}

	// A snapshot left by a different repository would publish its labels and counts twice.
	if state.Repository != name || state.Type != cfg.Repositories[name].Type {
		return nil, fault.New("status snapshot does not match the configured repository")
	}

	// A clock rollback can leave a stopped daemon's last heartbeat in the future.
	// A live daemon refreshes the file's time even when a long operation delays its content.
	now := time.Now()
	heartbeatAge, contentAge := now.Sub(info.ModTime()), now.Sub(state.Updated)

	switch {
	case heartbeatAge < -statusStaleAfter:
		state.Running = false
		state.Warnings = append(state.Warnings, "status snapshot file time is in the future")
	case heartbeatAge > statusStaleAfter:
		state.Running = false
		state.Warnings = append(state.Warnings, "status snapshot is stale; daemon may be stopped")
	case contentAge < -statusStaleAfter:
		state.Warnings = append(state.Warnings, "status content timestamp is in the future")
	case contentAge > statusStaleAfter:
		state.Warnings = append(state.Warnings, "repository busy; status content dates from "+
			state.Updated.Format(time.RFC3339))
	}

	return &state, nil
}
