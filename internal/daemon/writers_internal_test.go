package daemon

import (
	"log/slog"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/grouping"
)

// The last events of cp or install are resolved after it exited. They belong to the writer of the first ones, not
// to a second actor that would leave the file without any.
func TestExitedWriterDoesNotConflictWithItself(t *testing.T) {
	t.Parallel()

	command := exec.CommandContext(t.Context(), "cat")

	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	err = command.Start()
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	runner := new(worker)
	runner.logger = slog.New(slog.DiscardHandler)

	manager := grouping.New(
		config.Grouping{ByProcess: true, ByUser: true, PreferLoginUID: false}, time.Second, time.Minute,
	)
	written := event.Raw{
		Path: filepath.Join(t.TempDir(), "file"), Backend: event.Fanotify, Operation: event.Create, Time: now,
		PID: command.Process.Pid, Process: 1, SinceBoot: event.SinceBoot() + time.Second,
	}

	manager.Add(runner.resolveProcess(t.Context(), written))

	err = input.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = command.Wait()
	if err != nil {
		t.Fatal(err)
	}

	written.Operation = event.Write
	manager.Add(runner.resolveProcess(t.Context(), written))

	groups := manager.DueWithAttributionDelay(now, true, 0)
	if len(groups) != 1 || !groups[0].Actor.Known || groups[0].Actor.PID != written.PID || groups[0].Reason != "" {
		t.Fatalf("the writer conflicted with itself: %+v", groups)
	}
}
