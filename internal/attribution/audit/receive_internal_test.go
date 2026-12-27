package audit

import (
	"syscall"
	"testing"
	"time"

	"github.com/elastic/go-libaudit/v2"
	"golang.org/x/sys/unix"

	"github.com/inode64/fsledger/internal/event"
	"github.com/inode64/fsledger/internal/fault"
)

// failingNetlink answers one error for each call, as the real socket does, and then has nothing to read.
type failingNetlink struct {
	libaudit.NetlinkSendReceiver

	failures []error
}

func (netlink *failingNetlink) Receive(bool, libaudit.NetlinkParser) ([]syscall.NetlinkMessage, error) {
	if len(netlink.failures) == 0 {
		return nil, unix.EAGAIN
	}

	failure := netlink.failures[0]
	netlink.failures = netlink.failures[1:]

	return nil, failure
}

func (*failingNetlink) Close() error { return nil }

// A privileged process can send to the Audit socket. The library refuses that message, and the kernel records
// that follow it still name their writers.
func TestRefusedMessageKeepsAttribution(t *testing.T) {
	t.Parallel()
	provider := processor(t)
	refused := &failingNetlink{
		NetlinkSendReceiver: nil,
		failures:            []error{fault.New("message received was not from the kernel")},
	}
	provider.client = &libaudit.AuditClient{Netlink: refused}

	if !provider.receive() || len(refused.failures) > 0 {
		t.Fatal("a refused message ended the attribution")
	}

	path := auditFixture(t)
	observedAt := time.Now().Add(-2 * matchWindow)
	pushLines(t, provider, fixture(t, observedAt, 10, 1001, path))

	actor := provider.Resolve(
		t.Context(),
		event.Raw{Path: path, Time: observedAt, Operation: event.Write, Backend: event.Inotify},
		"fsledger",
	)
	if !actor.Known || actor.UID != 1001 {
		t.Fatalf("a refused message hid the writer: %+v", actor)
	}

	// A socket that fails is not read again: it would fail forever.
	provider.client = &libaudit.AuditClient{
		Netlink: &failingNetlink{NetlinkSendReceiver: nil, failures: []error{unix.EBADF}},
	}

	if provider.receive() {
		t.Fatal("a broken socket was read again")
	}
}
