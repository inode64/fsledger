package proc

import (
	"os"
	"os/exec"
	"testing"

	"github.com/prometheus/procfs"
	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/resource"
)

// A command that exits while its program is read keeps the user read before, and nothing that may belong to the next
// process with its PID.
func TestProcessExitingDuringEnrichmentKeepsItsUser(t *testing.T) {
	t.Parallel()

	self, err := procfs.NewProc(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}

	user := event.Actor{PID: self.PID, StartTime: 1, Known: true, UserKnown: true}

	running := openPIDFD(t, self.PID)
	if actor := enrichWhileAlive(self, running, user); actor.Executable == "" || actor.Command == "" {
		t.Fatalf("a running process lost its program: %+v", actor)
	}

	command := exec.CommandContext(t.Context(), "cat")

	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}

	err = command.Start()
	if err != nil {
		t.Fatal(err)
	}

	exited := openPIDFD(t, command.Process.Pid)

	err = input.Close()
	if err != nil {
		t.Fatal(err)
	}

	err = command.Wait()
	if err != nil {
		t.Fatal(err)
	}

	// The directory of this process stands for that of another one that took the PID.
	if actor := enrichWhileAlive(self, exited, user); actor != user {
		t.Fatalf("a program read after the exit was kept, or the user was lost: %+v", actor)
	}
}

func openPIDFD(t *testing.T, pid int) *os.File {
	t.Helper()

	descriptor, err := unix.PidfdOpen(pid, 0)
	if err != nil {
		t.Skip("pidfd unavailable:", err)
	}

	pidfd := os.NewFile(uintptr(descriptor), "pidfd")

	t.Cleanup(func() { resource.Close(pidfd) })

	return pidfd
}
