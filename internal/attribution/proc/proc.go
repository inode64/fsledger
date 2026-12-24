// Package proc enriches observed PIDs using procfs; disappearing processes are normal.
package proc

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/prometheus/procfs"
	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/fault"
)

// Resolve reads start time before and after enrichment and checks pidfd liveness.
// Without a pidfd, the process must provably predate the event: its PID may have been reused.
// Nothing is cached per process, avoiding stale identities after PID reuse.
func Resolve(ctx context.Context, raw event.Raw) event.Actor {
	return resolveActor(ctx, raw, nil)
}

func resolveActor(ctx context.Context, raw event.Raw, observedAt *time.Time) event.Actor {
	if ctx.Err() != nil || raw.PID <= 0 {
		return event.Actor{}
	}

	if raw.Reaped {
		return event.Actor{UnavailableReason: "writer exited before the event was read (FAN_NOPIDFD)"}
	}

	liveErr := alive(raw.PIDFD)
	if liveErr != nil {
		return event.Actor{UnavailableReason: liveErr.Error()}
	}

	process, err := procfs.NewProc(raw.PID)
	if err != nil {
		return event.Actor{UnavailableReason: "open process: " + err.Error()}
	}

	stat, err := process.Stat()
	if err != nil {
		return event.Actor{UnavailableReason: "read process stat: " + err.Error()}
	}

	if observedAt != nil {
		// The boot time from the clocks: ProcStat.StartTime would read /proc/stat again for every Audit record.
		birth, known := StartTime(stat.Starttime)
		if !known || !birth.Before(time.Unix(observedAt.Unix()-1, 0)) {
			return event.Actor{}
		}
	} else if raw.PIDFD == nil && !startedBefore(stat.Starttime, raw.SinceBoot) {
		return event.Actor{UnavailableReason: "process not proven to predate the event; its PID may have been reused"}
	}

	actor := event.Actor{PID: raw.PID, StartTime: stat.Starttime, Known: true}

	enrich(process, &actor)

	after, err := process.Stat()
	if err != nil {
		return event.Actor{UnavailableReason: "recheck process stat: " + err.Error()}
	}

	if after.Starttime != stat.Starttime {
		return event.Actor{UnavailableReason: "process start time changed"}
	}

	liveErr = alive(raw.PIDFD)
	if liveErr != nil {
		return event.Actor{UnavailableReason: liveErr.Error()}
	}

	return actor
}

func alive(pidfd *os.File) error {
	if pidfd == nil {
		return nil
	}

	descriptor := pidfd.Fd()
	if descriptor > math.MaxInt32 {
		return fault.New("invalid pidfd")
	}

	fds := []unix.PollFd{{Fd: int32(descriptor), Events: unix.POLLIN, Revents: 0}}

	// The runtime preempts goroutines with signals, which can interrupt even a poll that does not wait.
	ready, err := unix.Poll(fds, 0)
	for errors.Is(err, unix.EINTR) {
		ready, err = unix.Poll(fds, 0)
	}

	if err != nil {
		return fault.Wrap("poll pidfd", err)
	}

	if ready != 0 {
		return fault.New("pidfd reports exited process or invalid descriptor")
	}

	return nil
}

func enrich(process procfs.Proc, actor *event.Actor) {
	status, err := process.NewStatus()
	if err == nil && status.UIDs[0] <= math.MaxUint32 && status.UIDs[1] <= math.MaxUint32 {
		//nolint:gosec // Linux supplies bounded descriptors/UIDs; the adjacent checks or ABI define the range.
		actor.UID = uint32(status.UIDs[0])
		//nolint:gosec // Linux supplies bounded descriptors/UIDs; the adjacent checks or ABI define the range.
		actor.EUID = uint32(status.UIDs[1])
		actor.UserKnown = true
	}

	executable, executableErr := process.Executable()
	if executableErr == nil {
		actor.Executable = executable
	}

	command, commandErr := process.CmdLine()
	if commandErr == nil {
		actor.Command = strings.Join(command, " ")
	}

	enrichLogin(actor)
}

func enrichLogin(actor *event.Actor) {
	base := "/proc/" + strconv.Itoa(actor.PID)

	//nolint:gosec // The path is configured locally or built from a kernel PID; no remote path input is accepted.
	login, err := os.ReadFile(filepath.Join(base, "loginuid"))
	if err == nil {
		uid, parseErr := strconv.ParseUint(strings.TrimSpace(string(login)), 10, 32)
		if parseErr == nil && uid != math.MaxUint32 {
			actor.LoginUID = uint32(uid)
			actor.LoginKnown = true
		}
	}
}
