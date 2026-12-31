// Package cli implements shared foreground and daemon entry points.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"

	"github.com/inode64/fsledger/internal/fault"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/daemon"
	"github.com/inode64/fsledger/internal/doctor"
	"github.com/inode64/fsledger/internal/notify"
)

// Run parses commands and returns errors to the thin executable entry points.
func Run(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return fault.New(usageSummary)
	}

	command := args[0]
	if command == "--help" || command == "-h" || command == "help" {
		_, err := fmt.Fprintln(stdout, usageText)

		return fault.Wrap("write help", err)
	}

	if command == "--version" || command == "-version" || command == "version" {
		return printVersion(stdout)
	}

	if command == commandRestore {
		return runRestore(args[1:], stdout, stderr)
	}

	if command == commandMetrics {
		return runMetrics(args[1:], stdout, stderr)
	}

	if command == commandCompletion {
		return runCompletion(args[1:], stdout, stderr)
	}

	if command == commandComplete {
		return runComplete(args[1:], stdout)
	}

	if command == commandMCP {
		return runMCP(args[1:], os.Stdin, stdout, stderr)
	}

	return runConfigured(command, args[1:], stdout, stderr)
}

func runConfigured(command string, arguments []string, stdout, stderr io.Writer) error {
	action := ""

	flags, path := configurationFlags(command, stderr)
	flags.Usage = func() { printConfiguredHelp(flags) }

	debug := flags.Bool("debug", false, "run: debug logging")

	effective, recipients := checkFlags(flags)
	repository := flags.String("repository", "",
		"repository name for flush, verify, dedupe, report preview and outbox clear")
	forget := flags.Bool("forget-unmounted", false,
		"verify: forget recorded filesystems that are not mounted and record what is there now")

	operands, done, err := parseCommand(flags, arguments, stdout)
	if done {
		return err
	}

	// An unknown command is reported as such, whatever operands follow it.
	if !repositoryCommand(command) &&
		!slices.Contains([]string{commandCheck, commandDoctor, commandStatus, commandRun}, command) {
		return fault.New(fmt.Sprintf("unknown command %q", command))
	}

	err = misplacedFlag(flags, command)
	if err != nil {
		return err
	}

	if (command == commandReport || command == commandOutbox) && len(operands) > 0 {
		action, operands = operands[0], operands[1:]
	}

	if len(operands) != 0 {
		return fault.New("unexpected arguments")
	}

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}

	return dispatch(stdout, stderr, cfg, command, action, *repository, options{
		debug: *debug, effective: *effective, recipients: *recipients, forgetUnmounted: *forget,
	})
}

func checkFlags(flags *flag.FlagSet) (*bool, *bool) {
	effective := flags.Bool("effective", false, "check: show resolved configuration without credentials")
	recipients := flags.Bool("recipients", false,
		"check: ask each mail server whether it accepts the configured addresses")

	return effective, recipients
}

// options are the switches a command may accept; misplacedFlag rejects the others.
type options struct {
	debug, effective, recipients, forgetUnmounted bool
}

// repositoryCommand identifies the commands in runConfigured that take --repository.
// Restore parses its own flags.
func repositoryCommand(command string) bool {
	return slices.Contains([]string{commandFlush, commandReport, commandOutbox, commandVerify, commandDedupe}, command)
}

func acceptsFlag(command, name string) bool {
	switch name {
	case "debug":
		return command == commandRun
	case "effective", "recipients":
		return command == commandCheck
	case "repository":
		return repositoryCommand(command)
	case "forget-unmounted":
		return command == commandVerify
	default:
		return true
	}
}

// The parser knows all flags so it can diagnose a misplaced one, but help only lists the accepted ones.
func printConfiguredHelp(flags *flag.FlagSet) {
	visible := flag.NewFlagSet(flags.Name(), flag.ContinueOnError)
	visible.SetOutput(flags.Output())

	flags.VisitAll(func(option *flag.Flag) {
		if acceptsFlag(flags.Name(), option.Name) {
			visible.Var(option.Value, option.Name, option.Usage)
			// A value supplied before --help is not the default.
			visible.Lookup(option.Name).DefValue = option.DefValue
		}
	})

	visible.Usage()
}

// misplacedFlag rejects an option given to a command that would ignore it silently.
func misplacedFlag(flags *flag.FlagSet, command string) error {
	var err error

	flags.Visit(func(option *flag.Flag) {
		if err == nil && !acceptsFlag(command, option.Name) {
			err = fault.New("--" + option.Name + " is not accepted by " + command)
		}
	})

	return err
}

func dispatch(
	stdout, stderr io.Writer,
	cfg *config.Config,
	command, action, repository string,
	switches options,
) error {
	switch command {
	case commandCheck:
		return checkCommand(context.Background(), stdout, cfg, switches)
	case commandDoctor:
		return doctor.Print(stdout, cfg)
	case commandStatus:
		return printStatus(stdout, cfg)
	case commandFlush:
		err := daemon.RequestFlush(cfg, repository)
		if err != nil {
			return err
		}

		_, err = fmt.Fprintln(stdout, "Flush requested; check status for completion")

		return fault.Wrap("write flush result", err)
	case commandRun:
		return serve(stderr, cfg, switches.debug)
	case commandReport:
		if action != "preview" {
			return fault.New("report requires preview")
		}

		return previewReport(context.Background(), stdout, cfg, repository)
	case commandOutbox:
		if action != "clear" {
			return fault.New("outbox requires clear")
		}

		return clearOutbox(context.Background(), stdout, cfg, repository)
	case commandVerify:
		return verifyCommand(context.Background(), stdout, cfg, repository, switches.forgetUnmounted)
	case commandDedupe:
		return dedupeCommand(context.Background(), stdout, cfg, repository)
	default:
		return fault.New(fmt.Sprintf("unknown command %q", command))
	}
}

func checkCommand(ctx context.Context, stdout io.Writer, cfg *config.Config, switches options) error {
	if switches.effective && switches.recipients {
		return fault.New("--effective and --recipients cannot be combined")
	}

	err := checkConfiguration(cfg)
	if err != nil {
		return err
	}

	if switches.effective {
		return printEffective(stdout, cfg)
	}

	err = printCheck(stdout, cfg)
	if err != nil || !switches.recipients {
		return err
	}

	return checkRecipients(ctx, stdout, cfg, notify.New(nil))
}

// checkConfiguration inspects state locations and renders notification templates, which loading only
// parses: one that cannot render an event would keep every alert to its notifier retrying.
func checkConfiguration(cfg *config.Config) error {
	err := cfg.CheckPaths()
	if err != nil {
		return err
	}

	return notify.CheckTemplates(cfg)
}

const (
	commandCheck   = "check"
	commandDoctor  = "doctor"
	commandStatus  = "status"
	commandFlush   = "flush"
	commandRun     = "run"
	commandReport  = "report"
	commandRestore = "restore"
	commandOutbox  = "outbox"
	commandVerify  = "verify"
	commandDedupe  = "dedupe"
	commandMetrics = "metrics"
	commandMCP     = "mcp"

	commandCompletion = "completion"
	// commandComplete is what the completion script runs, with the words typed so far.
	commandComplete = "__complete"
)
