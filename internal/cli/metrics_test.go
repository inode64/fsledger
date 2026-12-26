package cli_test

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/cli"
	"github.com/inode64/fsledger/internal/daemon"
)

const metricsCommand = "metrics"

func runMetrics(root string) (string, error) {
	var stdout bytes.Buffer

	err := cli.Run([]string{metricsCommand, "-c", filepath.Join(root, fixtureMainYaml)}, &stdout, io.Discard)

	return stdout.String(), err
}

// writeSnapshot replaces the snapshot of a repository of writeStatusFixture.
func writeSnapshot(t *testing.T, root, name string, contents []byte) {
	t.Helper()

	err := os.WriteFile(filepath.Join(root, "run", name+".json"), contents, 0o600)
	if err != nil {
		t.Fatal(err)
	}
}

func TestMetricsDescribeEveryRepository(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeStatusFixture(t, root)

	snapshot, err := json.Marshal(daemon.Status{
		Repository: "zz", Type: "db", Updated: time.Now(), Running: true,
		Warnings: []string{"a message"}, UnstablePaths: []string{"/srv/private"}, LastPublishError: "refused",
		LastReconciliation: time.Unix(1_800_000_000, 0),
		Catalog:            catalog.Stats{Entries: 1234567, NotificationOverflow: 2},
	})
	if err != nil {
		t.Fatal(err)
	}

	writeSnapshot(t, root, "zz", snapshot)

	output, err := runMetrics(root)
	if err != nil {
		t.Fatal(err)
	}

	for _, line := range []string{
		"# TYPE fsledger_running gauge",
		// web has no snapshot yet: only that it does not run is known.
		`fsledger_running{repository="web",type="db"} 0`,
		`fsledger_running{repository="zz",type="db"} 1`,
		`fsledger_warnings{repository="zz",type="db"} 1`,
		`fsledger_unstable_paths{repository="zz",type="db"} 1`,
		`fsledger_entries{repository="zz",type="db"} 1234567`,
		`fsledger_last_reconciliation_timestamp_seconds{repository="zz",type="db"} 1800000000`,
		"# TYPE fsledger_notification_overflows_total counter",
		`fsledger_notification_overflows_total{repository="zz",type="db"} 2`,
		`fsledger_publish_failed{repository="zz",type="db"} 1`,
	} {
		if strings.Count(output, line+"\n") != 1 {
			t.Errorf("want one line %q in\n%s", line, output)
		}
	}

	for _, absent := range []string{
		`fsledger_warnings{repository="web"`,
		"fsledger_last_published_timestamp_seconds", // Never published.
		"a message", "/srv/private", "refused",
	} {
		if strings.Contains(output, absent) {
			t.Errorf("%q in\n%s", absent, output)
		}
	}
}

func TestMetricsLeaveOutUnreadableSnapshots(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeStatusFixture(t, root)
	writeSnapshot(t, root, "web", []byte("{"))

	output, err := runMetrics(root)
	if err != nil || strings.Contains(output, `"web"`) || !strings.Contains(output, `"zz"`) {
		t.Fatalf("error %v, output\n%s", err, output)
	}

	writeSnapshot(t, root, "zz", []byte("{"))

	output, err = runMetrics(root)
	if err == nil || output != "" || !strings.Contains(err.Error(), "status unavailable for web") {
		t.Fatalf("error %v, output\n%s", err, output)
	}
}

func TestMetricsRejectMisidentifiedSnapshots(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeStatusFixture(t, root)
	writeSnapshot(t, root, "web", []byte(`{"repository":"zz","type":"db","running":true}`))
	writeSnapshot(t, root, "zz", []byte("null"))

	output, err := runMetrics(root)
	if err == nil || output != "" || !strings.Contains(err.Error(), "status unavailable for web") ||
		!strings.Contains(err.Error(), "status unavailable for zz") {
		t.Fatalf("want both snapshots rejected, got error %v and output %q", err, output)
	}
}
