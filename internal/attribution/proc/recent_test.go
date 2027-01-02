package proc_test

import (
	"os"
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/attribution/proc"
	"github.com/inode64/fsledger/internal/event"
)

// cp, install or sed exit right after their last write: the events read too late belong to the same process.
func TestRecentKeepsIdentityOfExitedWriter(t *testing.T) {
	t.Parallel()

	const writer, other = 7, 8

	command := exec.CommandContext(t.Context(), "cat")

	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	err = command.Start()
	if err != nil {
		t.Fatal(err)
	}

	recent := new(proc.Recent)
	raw := event.Raw{PID: command.Process.Pid, Process: writer, SinceBoot: readLater(t)}
	live := recent.Resolve(t.Context(), raw)

	err = input.Close()
	if err != nil {
		t.Fatal(err)
	}

	// Until its parent waits for it, an exited process keeps its user but not its program.
	err = unix.Waitid(unix.P_PID, command.Process.Pid, nil, unix.WEXITED|unix.WNOWAIT, nil)
	if err != nil {
		t.Fatal(err)
	}

	if exited := recent.Resolve(t.Context(), raw); exited != live {
		t.Fatalf("the exited writer lost its program: live=%+v exited=%+v", live, exited)
	}

	err = command.Wait()
	if err != nil {
		t.Fatal(err)
	}

	if exited := recent.Resolve(t.Context(), raw); !live.Known || exited != live {
		t.Fatalf("the exited writer lost its identity: live=%+v exited=%+v", live, exited)
	}

	raw.Reaped = true

	// The PID alone proves nothing: another process may have taken it.
	for _, process := range []uint64{0, other} {
		raw.Process = process

		if actor := recent.Resolve(t.Context(), raw); actor.Known || actor.UnavailableReason == "" {
			t.Fatalf("process %d took the identity of a writer with its PID: %+v", process, actor)
		}
	}
}

func TestObservedWriterIsKnownOnceItExits(t *testing.T) {
	t.Parallel()

	const writer = 7

	raw := event.Raw{PID: os.Getpid(), SinceBoot: readLater(t)}
	recent := new(proc.Recent)

	// Without an identity that outlives the process, nothing could find it again.
	recent.Observe(t.Context(), raw)

	raw.Process = writer
	exited := event.Raw{PID: raw.PID, Process: writer, Reaped: true}

	if actor := recent.Resolve(t.Context(), exited); actor.Known {
		t.Fatalf("a writer without identity was remembered: %+v", actor)
	}

	recent.Observe(t.Context(), raw)

	if actor := recent.Resolve(t.Context(), exited); !actor.Known || actor.PID != raw.PID {
		t.Fatalf("the writer observed when its event was read was lost: %+v", actor)
	}
}

func TestRecentForgetsOldWriters(t *testing.T) {
	t.Parallel()

	const writers = 1500

	recent := new(proc.Recent)
	live := event.Raw{PID: os.Getpid(), SinceBoot: readLater(t)}

	for live.Process = 1; live.Process <= writers; live.Process++ {
		recent.Resolve(t.Context(), live)
	}

	remembered := 0

	for process := uint64(1); process <= writers; process++ {
		if recent.Resolve(t.Context(), event.Raw{PID: live.PID, Process: process, Reaped: true}).Known {
			remembered++
		}
	}

	if remembered == 0 || remembered == writers {
		t.Fatal("unbounded or empty memory of writers:", remembered)
	}
}
