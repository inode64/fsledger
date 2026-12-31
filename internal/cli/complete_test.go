package cli_test

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/cli"
)

// TestCompletionOffersWhatTheUsageNames completes lines whose last word is the one being typed.
func TestCompletionOffersWhatTheUsageNames(t *testing.T) {
	t.Parallel()

	const (
		clearAction = "clear"
		checkModes  = effectiveFlag + " " + recipientsFlag
	)

	root := t.TempDir()
	inventoryRepository(t, root, "type: db\npaths: ["+root+"/source]\n")
	configuration := filepath.Join(root, fixtureMainYaml)

	for _, test := range []struct{ line, want string }{
		{"re", "report restore"},
		{"--", "--version"},
		{"nothing ", ""},
		{"check ", checkModes + " -c"},
		{"check --effective ", effectiveFlag + " -c"},
		{"check --recipients --e", ""},
		{"check -effective=1 --", effectiveFlag},
		{"check --recipients=false --", checkModes},
		{"check --effective --effective=0 --", checkModes},
		{"check --recipients=TRUE -c config.yaml --", recipientsFlag},
		{"check -c --effective --", checkModes},
		{"verify --f", "--forget-unmounted"},
		{"outbox ", clearAction},
		{"outbox clear ", "--repository -c"},
		{"outbox -c " + configuration + " cl", clearAction},
		{"outbox -- cl", clearAction},
		{"outbox -- clear ", ""},
		{"restore -- --", ""},
		{"restore -- --overwrite=a", ""},
		{"restore -- --overwrite ", ""},
		{"restore --destination -- --da", dateFlag},
		{"restore --destination -- --overwrite=a", "--overwrite=always"},
		{"status -c " + configuration + " --repository=inv", ""},
		{"flush -c " + configuration + " -- --repository=inv", ""},
		{"restore ", ""},
		{"restore -", "--date --destination --dry-run --overwrite --repository -c"},
		{"restore --overwrite a", "always"},
		{"restore --overwrite=", "--overwrite=always --overwrite=newer --overwrite=off"},
		{"restore --dry-run --overwrite o", "off"},
		{"mcp --client ", ""},
		{"completion ", "bash"},
		{"flush -c " + configuration + " --repository ", fixtureRepository},
		{"flush -c=" + configuration + " --repository=inv", "--repository=" + fixtureRepository},
		{"flush -c " + root + "/missing.yaml --repository ", ""},
	} {
		var output, stderr bytes.Buffer

		err := cli.Run(append([]string{"__complete"}, strings.Split(test.line, " ")...), &output, &stderr)
		if err != nil || stderr.Len() != 0 {
			t.Errorf("completing %q: error %v, stderr %q", test.line, err, stderr.String())
		}

		if got := strings.Join(strings.Fields(output.String()), " "); got != test.want {
			t.Errorf("completing %q = %q; want %q", test.line, got, test.want)
		}
	}
}

func TestCompletionPrintsTheScript(t *testing.T) {
	t.Parallel()

	var output bytes.Buffer

	const command = "completion"

	err := cli.Run([]string{command, "bash"}, &output, &output)
	if err != nil || !strings.HasSuffix(output.String(), "\ncomplete -o default -F _fsledger fsledger\n") ||
		!strings.Contains(output.String(), " __complete ") {
		t.Fatalf("completion bash = %q, error %v", output.String(), err)
	}

	for _, args := range [][]string{{command}, {command, "tcsh"}} {
		err = cli.Run(args, &output, &output)
		if err == nil || !strings.Contains(err.Error(), "fsledger completion bash") {
			t.Errorf("Run(%q) = %v; want its usage", args, err)
		}
	}
}
