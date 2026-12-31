package cli

import (
	"flag"
	"io"
	"slices"
	"strings"
	"testing"
)

const (
	repo          = "repo"
	file          = "file"
	previewAction = "preview"
	clearAction   = "clear"
)

func TestSplitArgumentsKeepsFlagValuesAwayFromOperands(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name              string
		args              []string
		options, operands []string
	}{
		{"operands first", []string{"db", repo, "-c", file}, []string{"-c", file}, []string{"db", repo}},
		{"value between operands", []string{"db", "-c", file, repo}, []string{"-c", file}, []string{"db", repo}},
		{
			"a flag value is not an action",
			[]string{"--repository", previewAction, clearAction},
			[]string{"--repository", previewAction},
			[]string{clearAction},
		},
		{
			"inline value",
			[]string{"--repository=preview", clearAction},
			[]string{"--repository=preview"},
			[]string{clearAction},
		},
		{"boolean flag takes nothing", []string{"--debug", previewAction}, []string{"--debug"}, []string{previewAction}},
		{
			"separator keeps dashed names",
			[]string{"-c", file, "--", "-db", repo},
			[]string{"-c", file},
			[]string{"-db", repo},
		},
		{
			"a lone dash is an operand and hides no later option",
			[]string{"-", "-c", file},
			[]string{"-c", file},
			[]string{"-"},
		},
		{
			"unknown flag is left to the parser",
			[]string{"--bogus", previewAction},
			[]string{"--bogus"},
			[]string{previewAction},
		},
		{"missing value is left to the parser", []string{"db", repo, "-c"}, []string{"-c"}, []string{"db", repo}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			flags := flag.NewFlagSet("test", flag.ContinueOnError)
			flags.SetOutput(io.Discard)
			flags.String("c", "", "")
			flags.String("repository", "", "")
			flags.Bool("debug", false, "")

			options, operands := splitArguments(flags, testCase.args)
			if !slices.Equal(options, testCase.options) || !slices.Equal(operands, testCase.operands) {
				t.Fatalf("options %q operands %q", options, operands)
			}
		})
	}
}

func TestConfiguredHelpListsOnlyAcceptedFlags(t *testing.T) {
	t.Parallel()

	for command, want := range map[string]string{
		commandCheck:  "-c -effective -recipients -version",
		commandStatus: "-c -version",
		commandRun:    "-c -debug -version",
		commandVerify: "-c -forget-unmounted -repository -version",
		commandReport: "-c -repository -version",
	} {
		var output strings.Builder

		err := Run([]string{command, "-c", "custom.yaml", "--help"}, io.Discard, &output)
		if err != nil {
			t.Fatal(command, err)
		}

		var names []string

		for line := range strings.Lines(output.String()) {
			if strings.HasPrefix(line, "  -") {
				names = append(names, strings.Fields(line)[0])
			}
		}

		if got := strings.Join(names, " "); got != want || strings.Contains(output.String(), "custom.yaml") {
			t.Errorf("%s help lists %q, want %q with the original defaults", command, got, want)
		}
	}
}
