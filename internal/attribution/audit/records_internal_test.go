package audit

import (
	"strconv"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
)

// syscallField names the syscall in the fields of a SYSCALL record.
const syscallField = "syscall"

// syscallData builds the fields of a SYSCALL record: its name, then its arguments a0, a1... in order; an empty
// argument is left out.
func syscallData(name string, arguments ...string) map[string]string {
	data := map[string]string{syscallField: name}

	for index, argument := range arguments {
		if argument != "" {
			data["a"+strconv.Itoa(index)] = argument
		}
	}

	return data
}

// Only a syscall that can change a watched name or its contents counts, and an open only when it can write.
func TestAuditOperationClassifiesSyscalls(t *testing.T) {
	t.Parallel()

	const openAt = "openat"

	flags := func(value int) string { return strconv.FormatUint(uint64(value), 16) } //nolint:gosec // Open flags.

	for _, test := range []struct {
		data      map[string]string
		operation string
	}{
		{data: syscallData("pwrite64"), operation: event.Write},
		{data: syscallData("mkdirat"), operation: event.Create},
		{data: syscallData("rmdir"), operation: event.Remove},
		{data: syscallData("renameat2"), operation: event.Rename},
		{data: syscallData("fsetxattr"), operation: event.Attrib},
		{data: syscallData("lremovexattr"), operation: event.Attrib},
		{data: syscallData("open", "", flags(unix.O_RDONLY)), operation: ""},
		{data: syscallData("open", "", flags(unix.O_WRONLY)), operation: event.Write},
		{data: syscallData(openAt, "", "", flags(unix.O_CREAT|unix.O_TRUNC)), operation: event.Write},
		{data: syscallData(openAt, "", "", flags(unix.O_CLOEXEC|unix.O_NOFOLLOW)), operation: ""},
		{data: syscallData(openAt, "", "", "not hexadecimal"), operation: ""},
		{data: map[string]string{syscallField: "openat2", "oflag": "02000000"}, operation: ""},
		{data: map[string]string{syscallField: "openat2", "oflag": "0100101"}, operation: event.Write},
		{data: syscallData("read"), operation: ""},
	} {
		if got := auditOperation(test.data); got != test.operation {
			t.Errorf("%v: got %q, want %q", test.data, got, test.operation)
		}
	}
}

// A relative path is joined to the working directory only when every directory argument of an *at syscall is
// AT_FDCWD, in either width the kernel reports it: another descriptor's directory cannot be recovered.
func TestCWDRelativeRequiresATFDCWD(t *testing.T) {
	t.Parallel()

	const narrow, wide, descriptor = "ffffff9c", "ffffffffffffff9c", "3"

	for _, test := range []struct {
		data     map[string]string
		relative bool
	}{
		{data: syscallData("renameat2", narrow, "", wide), relative: true},
		{data: syscallData("renameat", narrow, "", descriptor), relative: false},
		{data: syscallData(syscallLinkAt, descriptor, "", narrow), relative: false},
		{data: syscallData("symlinkat", descriptor, wide), relative: true},
		{data: syscallData("symlinkat", "", descriptor), relative: false},
		{data: syscallData("fchmodat", descriptor), relative: false},
		{data: syscallData("utimensat", wide), relative: true},
		{data: syscallData("openat2", descriptor), relative: false},
		{data: syscallData("unlink"), relative: true},
	} {
		if got := cwdRelative(test.data); got != test.relative {
			t.Errorf("%v: got %t, want %t", test.data, got, test.relative)
		}
	}
}

// prune drops the observations too old to match any event and keeps the others in their order.
func TestPruneDropsExpiredObservations(t *testing.T) {
	t.Parallel()

	now := time.Now()
	provider := new(Provider)

	for _, age := range []time.Duration{2 * retention, 0, retention / 2, retention + time.Second} {
		var value observation

		value.time = now.Add(-age)
		provider.observations = append(provider.observations, value)
	}

	provider.prune()

	if len(provider.observations) != 2 || !provider.observations[0].time.Equal(now) ||
		!provider.observations[1].time.Equal(now.Add(-retention/2)) {
		t.Fatal("wrong observations kept", provider.observations)
	}
}
