package daemon_test

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/daemon"
)

func TestDedupeRepositoryDeduplicatesAfterEachScan(t *testing.T) {
	t.Parallel()

	fixture := newSourcesFixture(t)
	content := strings.Repeat("x", 256<<10)
	fixture.write(t, "one", content)
	fixture.write(t, "two", content)

	main := fmt.Sprintf(`storage: {path: %s}
runtime: %s
paths: {repositories: [dedupe.yaml]}
watch: {backend: polling, reconcile: {interval: 100ms}}
`, fixture.storage, fixture.runtime)

	for name, text := range map[string]string{
		mainYAML:      main,
		"dedupe.yaml": "type: dedupe\npaths: ['" + fixture.tree + "']",
	} {
		err := os.WriteFile(filepath.Join(fixture.root, name), []byte(text), 0o600)
		if err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := config.Load(filepath.Join(fixture.root, mainYAML))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)

	go func() { done <- daemon.Run(ctx, cfg, slog.New(slog.DiscardHandler)) }()

	// tmpfs and ext4 refuse to share extents; btrfs and reflink XFS share them, unless less than the
	// default 10% of the filesystem is free.
	waitFor(t, func() bool {
		status := fixture.status(t, "dedupe").Dedupe

		if status == nil {
			return false
		}

		summary := status.Summary

		return status.Result == "complete" && summary.Groups == 1 && len(summary.Errors) == 0 &&
			(summary.Unsupported == 1 || summary.Files == 1 || summary.Known == 1 || summary.LowSpace == 1)
	})

	cancel()

	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("daemon shutdown timed out")
	}
}
