package cli

import (
	_ "embed"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
)

const (
	completionUsage = "fsledger " + commandCompletion + " bash"

	optionConfiguration = "-c"
	optionRepository    = "--repository"
)

//go:embed fsledger.bash
var bashCompletion string

// runCompletion prints the script that makes bash ask commandComplete what to offer.
func runCompletion(args []string, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(commandCompletion, flag.ContinueOnError)
	flags.SetOutput(stderr)

	operands, done, err := parseCommand(flags, args, stdout)
	if done {
		return err
	}

	if len(operands) != 1 || operands[0] != "bash" {
		return fault.New("usage: " + completionUsage)
	}

	_, err = io.WriteString(stdout, bashCompletion)

	return fault.Wrap("write completion script", err)
}

// runComplete writes what the last of words can be, one candidate per line. Without a configuration that this user
// can read it only loses the names of the repositories.
func runComplete(words []string, stdout io.Writer) error {
	if len(words) == 0 {
		return nil
	}

	last := len(words) - 1

	choices := candidates(words[:last], words[last])
	slices.Sort(choices)

	for _, candidate := range slices.Compact(choices) {
		if !strings.HasPrefix(candidate, words[last]) {
			continue
		}

		_, err := fmt.Fprintln(stdout, candidate)
		if err != nil {
			return fault.Wrap("write completion", err)
		}
	}

	return nil
}

func candidates(before []string, current string) []string {
	if len(before) == 0 {
		return commandNames()
	}

	usage := usageOf(before[0])
	typed := usage.read(before[1:])
	name, _, assigned := strings.Cut(current, "=")

	switch {
	case typed.pending != "":
		return usage.values(typed.pending, typed.configuration)
	case assigned && !typed.operandsOnly:
		found := usage.values(name, typed.configuration)
		for index, value := range found {
			found[index] = name + "=" + value
		}

		return found
	case !strings.HasPrefix(current, "-") && typed.operands < len(usage.operands):
		return literals(usage.operands[typed.operands])
	case typed.operandsOnly:
		return nil
	default:
		if before[0] == commandCheck {
			usage.restrictCheckOptions(before[1:])
		}

		return slices.Collect(maps.Keys(usage.options))
	}
}

// commandNames reads the commands from usageText, so that a new one needs nothing here.
func commandNames() []string {
	var names []string

	for line := range strings.Lines(usageText) {
		commands, _ := usageFields(line)
		names = append(names, commands...)
	}

	return names
}

// A single synopsis may describe several commands with the same arguments.
func usageFields(line string) ([]string, []string) {
	_, synopsis, _ := strings.Cut(line, "fsledger ")
	fields := strings.Fields(synopsis)

	return strings.Split(fields[0], "|"), fields[1:]
}

// commandUsage is what usageText tells of a command: its options, each with its value as written there, and its
// operands.
type commandUsage struct {
	options  map[string]string
	operands []string
}

func usageOf(command string) commandUsage {
	usage := commandUsage{options: make(map[string]string), operands: nil}

	for line := range strings.Lines(usageText) {
		commands, arguments := usageFields(line)
		if slices.Contains(commands, command) {
			usage.add(arguments)
		}
	}

	return usage
}

// Parse completed words as check does: a repeated switch may turn a mode off,
// and a word that looks like a switch may be the value of -c.
func (usage *commandUsage) restrictCheckOptions(words []string) {
	flags, _ := configurationFlags(commandCheck, io.Discard)
	effective, recipients := checkFlags(flags)

	err := flags.Parse(words)
	if err != nil {
		return
	}

	if *effective {
		delete(usage.options, "--recipients")
	}

	if *recipients {
		delete(usage.options, "--effective")
	}
}

func (usage *commandUsage) add(fields []string) {
	option := ""

	for _, field := range fields {
		word := strings.Trim(field, "[]")

		switch {
		case strings.HasPrefix(word, "-"):
			for option = range strings.SplitSeq(word, "|") {
				usage.options[option] += ""
			}
		case option != "":
			usage.options[option] = word
			option = ""
		default:
			usage.operands = append(usage.operands, word)
		}

		if strings.HasSuffix(field, "]") {
			option = ""
		}
	}
}

// typedWords is what the words after a command already say.
type typedWords struct {
	configuration string
	// pending is the option whose value comes next.
	pending      string
	operands     int
	operandsOnly bool
}

func (usage *commandUsage) read(words []string) typedWords {
	typed := typedWords{configuration: config.DefaultPath, pending: "", operands: 0, operandsOnly: false}

	for index, word := range words {
		name, value, assigned := strings.Cut(word, "=")

		switch {
		case typed.pending != "":
			name, value, assigned = typed.pending, word, true
			typed.pending = ""
		case word == "--":
			typed.operandsOnly = true
			typed.operands += len(words) - index - 1

			return typed
		case !strings.HasPrefix(word, "-"):
			typed.operands++
		case !assigned && usage.options[name] != "":
			typed.pending = name
		}

		if assigned && name == optionConfiguration {
			typed.configuration = value
		}
	}

	return typed
}

func (usage *commandUsage) values(option, configuration string) []string {
	if option != optionRepository || usage.options[option] == "" {
		return literals(usage.options[option])
	}

	cfg, err := config.Load(configuration)
	if err != nil {
		return nil
	}

	return slices.Collect(maps.Keys(cfg.Repositories))
}

// literals are the words that usageText means as they are: a value in capitals, or the path of the configuration,
// stands for something else, which bash completes as a file.
func literals(word string) []string {
	if word == strings.ToUpper(word) || word == "configuration" {
		return nil
	}

	return strings.Split(word, "|")
}
