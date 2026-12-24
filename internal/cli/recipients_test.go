package cli_test

import (
	"bytes"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/cli"
	"github.com/inode64/fsledger/internal/resource"
)

// recipientsFlag makes check ask the mail servers about the configured addresses.
const recipientsFlag = "--recipients"

func TestCheckRecipientsFailsWhenARelayDoesNotAnswer(t *testing.T) {
	t.Parallel()

	// A port that was free a moment ago refuses the connection at once.
	listener, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	address := listener.Addr().String()
	resource.Close(listener)

	root := t.TempDir()
	writeFiles(t, root, map[string]string{
		fixtureMainYaml: "runtime: " + root + "/run\nstorage: {path: " + root + "/state}\n" +
			"paths: {repositories: [system.yaml], notifiers: [mail.yaml, chat.yaml]}\n",
		fixtureSystemYaml: "paths: ['" + root + "/absent']\n",
		fixtureMailYaml: "type: email\ndsn: smtps://" + address + "\nfrom: sender@example.org\n" +
			"to: [reader@example.org]\n",
		"chat.yaml": "type: slack\nurl: https://hooks.example/private-token\n",
	})

	main := filepath.Join(root, fixtureMainYaml)

	var output, stderr bytes.Buffer

	err = cli.Run([]string{checkCommand, "-c", main}, &output, &stderr)
	if err != nil || strings.Contains(output.String(), "Notifier") {
		t.Fatalf("plain check contacted a relay: %v %q", err, output.String())
	}

	output.Reset()

	err = cli.Run([]string{checkCommand, recipientsFlag, "-c", main}, &output, &stderr)
	if err == nil || !strings.Contains(err.Error(), "1 notifiers cannot deliver") ||
		!strings.Contains(output.String(), "Notifier mail: email delivery failed") ||
		!strings.Contains(output.String(), "Notifier chat: not checked, type slack") ||
		strings.Contains(output.String(), "private-token") {
		t.Fatalf("error=%v output=%q", err, output.String())
	}
}

func TestRecipientsFlagIsRefusedWhereItWouldBeIgnored(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	run := inventoryRepository(t, root, "paths: ['"+root+"/absent']\n")

	for _, arguments := range [][]string{{checkCommand, recipientsFlag, effectiveFlag}, {statusCommand, recipientsFlag}} {
		output, err := run(arguments...)
		if err == nil || output != "" {
			t.Fatalf("%q: error=%v output=%q", arguments, err, output)
		}
	}
}
