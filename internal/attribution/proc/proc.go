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

// Resolve keeps only what it read while the pidfd showed that the PID still belonged to the process, which lasts
// until its parent waits for it.
// Without a pidfd, the process must provably predate the event, as its PID may have been reused, and its start time
// is read again after enrichment.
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

	actor := event.Actor{PID: raw.PID, StartTime: stat.Starttime, Name: stat.Comm, Known: true}

	enrichUser(process, raw.PIDFD, &actor)

	if raw.PIDFD != nil {
		err = holdsPID(raw.PIDFD)
		if err != nil {
			return event.Actor{UnavailableReason: err.Error()}
		}

		return enrichWhileHeld(process, raw.PIDFD, actor)
	}

	return enrichAndRecheck(process, actor)
}

// enrichAndRecheck adds the program without a pidfd: only an unchanged start time tells that the PID still names the
// same process.
func enrichAndRecheck(process procfs.Proc, actor event.Actor) event.Actor {
	enrichLogin(process, &actor)
	enrichExecutable(process, &actor)
	enrichCommand(process, &actor)

	after, err := process.Stat()
	if err != nil {
		return event.Actor{UnavailableReason: "recheck process stat: " + err.Error()}
	}

	if after.Starttime != actor.StartTime {
		return event.Actor{UnavailableReason: "process start time changed"}
	}

	return actor
}

// enrichWhileHeld adds the login and the program to an actor whose PID was still its own. A short command is often
// gone meanwhile: it keeps the user and every detail read before.
func enrichWhileHeld(process procfs.Proc, pidfd *os.File, actor event.Actor) event.Actor {
	for _, enrich := range []func(procfs.Proc, *event.Actor){enrichLogin, enrichExecutable, enrichCommand} {
		detailed := actor
		enrich(process, &detailed)

		if holdsPID(pidfd) != nil {
			return actor
		}

		actor = detailed
	}

	return actor
}

// holdsPID fails once the PID may belong to another process. An exited process keeps it, with its user, until its
// parent waits for it. Without permission to signal the process, only a running one is known to hold it.
func holdsPID(pidfd *os.File) error {
	descriptor := pidfd.Fd()
	if descriptor > math.MaxInt32 {
		return fault.New("invalid pidfd")
	}

	err := unix.PidfdSendSignal(int(descriptor), 0, nil, 0)
	if err == nil {
		return nil
	}

	if errors.Is(err, unix.ESRCH) {
		return fault.New("writer exited before it was identified")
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

// enrichUser asks the pidfd first, since Linux 6.13 one call that takes a fraction of reading procfs: a command such as
// chmod is gone some 20 microseconds after its event is read.
func enrichUser(process procfs.Proc, pidfd *os.File, actor *event.Actor) {
	if pidfd != nil {
		var info unix.PidfdInfo

		info.Mask = unix.PIDFD_INFO_CREDS

		err := unix.IoctlPidfdInfo(int(pidfd.Fd()), &info)
		if err == nil && info.Mask&unix.PIDFD_INFO_CREDS != 0 {
			actor.UID, actor.EUID, actor.UserKnown = info.Ruid, info.Euid, true

			return
		}
	}

	status, err := process.NewStatus()
	if err == nil && status.UIDs[0] <= math.MaxUint32 && status.UIDs[1] <= math.MaxUint32 {
		//nolint:gosec // Linux supplies bounded descriptors/UIDs; the adjacent checks or ABI define the range.
		actor.UID = uint32(status.UIDs[0])
		//nolint:gosec // Linux supplies bounded descriptors/UIDs; the adjacent checks or ABI define the range.
		actor.EUID = uint32(status.UIDs[1])
		actor.UserKnown = true
	}
}

func enrichExecutable(process procfs.Proc, actor *event.Actor) {
	executable, err := process.Executable()
	if err == nil {
		actor.Executable = executable
	}
}

func enrichCommand(process procfs.Proc, actor *event.Actor) {
	command, err := process.CmdLine()
	if err == nil {
		actor.Command = strings.Join(command, " ")
	}
}

func enrichLogin(process procfs.Proc, actor *event.Actor) {
	base := "/proc/" + strconv.Itoa(process.PID)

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
