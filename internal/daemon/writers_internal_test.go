package daemon

import (
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/grouping"
	"github.com/inode64/fsledger/internal/mountinfo"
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

// cp -r fills each directory it creates while fanotify is still marking it, and rm -r deletes each one right after
// its files. What inotify tells of them meanwhile, without an actor, is no second writer.
func TestKernelTreeKeepsItsWriter(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	source := runner.status.Paths[0]

	runner.startBoundary(t.Context(), source, mountinfo.Mount{Point: source, Type: "ext4"}, runner.matcher)

	if !runner.nativeCovers(t.Context(), event.Raw{Backend: event.Inotify, Path: filepath.Join(source, "file")}) {
		t.Skip("fanotify unavailable, or without directory names")
	}

	runner.startForwarding(t.Context())
	t.Cleanup(runner.stopWatching)

	tree := filepath.Join(source, "plugin")

	for range 5 {
		for index := range 8 {
			plugin := filepath.Join(tree, strconv.Itoa(index))
			assets := filepath.Join(plugin, "assets")

			err := errors.Join(
				os.MkdirAll(assets, 0o700), os.WriteFile(filepath.Join(assets, "style.css"), nil, 0o600),
				os.WriteFile(filepath.Join(plugin, "plugin.php"), nil, 0o600),
			)
			if err != nil {
				t.Fatal(err)
			}
		}

		assertOwnChanges(t, runner, "creation")

		err := os.RemoveAll(tree)
		if err != nil {
			t.Fatal(err)
		}

		assertOwnChanges(t, runner, "deletion")
	}
}

// assertOwnChanges groups the events of a change once no more arrive: all must name this process.
func assertOwnChanges(t *testing.T, runner *worker, change string) {
	t.Helper()

	const quiet = 200 * time.Millisecond

	for waiting := true; waiting; {
		select {
		case raw := <-runner.queue.Channel:
			runner.accept(*raw)
		case <-time.After(quiet):
			waiting = false
		}
	}

	groups := runner.manager.DueWithAttributionDelay(time.Now(), true, 0)
	if len(groups) != 1 || groups[0].Actor.PID != os.Getpid() || runner.contaminated {
		t.Fatalf("%s left without its writer: %+v", change, groups)
	}
}
