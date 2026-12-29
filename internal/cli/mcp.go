package cli

import (
	"context"
	"encoding/json/v2"
	"errors"
	"flag"
	"io"
	"path"
	"syscall"
	"time"

	"go.yaml.in/yaml/v4"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/mcpserver"
	"github.com/inode64/fsledger/internal/mirror"
)

const (
	mcpUsage   = "fsledger " + commandMCP + " --client NAME [-c configuration]"
	mcpTimeout = 30 * time.Second

	defaultCommits = 20
	maxCommits     = 100
	maxCommitPaths = 50
)

// runMCP answers an MCP client on standard input and output with the access that mcp.yaml gives it.
func runMCP(args []string, stdin io.ReadCloser, stdout, stderr io.Writer) error {
	flags := flag.NewFlagSet(commandMCP, flag.ContinueOnError)
	flags.SetOutput(stderr)
	configuration := flags.String("c", config.DefaultPath, "configuration path")
	client := flags.String("client", "", "client name in "+config.MCPFile+", next to the configuration")

	operands, done, err := parseCommand(flags, args, stdout)
	if done {
		return err
	}

	if len(operands) != 0 || *client == "" {
		return fault.New("usage: " + mcpUsage)
	}

	access := func() (config.Access, error) { return config.MCPAccess(*configuration, *client) }

	return mcpserver.Serve(context.Background(), stdin, stdout, access, mcpTools(*configuration))
}

// mcpTools are the questions of the command line that are cheap to answer while the daemon runs. doctor marks whole
// trees, check --recipients contacts mail servers, and report preview needs the daemon stopped.
func mcpTools(configuration string) []mcpserver.Tool {
	return []mcpserver.Tool{
		mcpserver.NewTool("status",
			"State of each repository, as fsledger status shows it: whether it runs, detectors, scans, inventory, "+
				"pending work, sources that are not watched, warnings and Git publication.",
			config.AccessRead, timed(configuration, statusAnswer)),
		mcpserver.NewTool("check",
			"Whether the configuration is valid, with the number of sources of each repository and those absent or "+
				"skipped. The tool configuration gives the reason when it is not valid.",
			config.AccessRead, timed(configuration, checkAnswer)),
		mcpserver.NewTool("history",
			"Commits of a Git repository, the newest first, with who or what made each change when Linux could "+
				"tell and up to 50 of the changed paths (A added, M modified, D deleted, T type changed). It never "+
				"shows contents.",
			config.AccessRead, timed(configuration, historyAnswer)),
		mcpserver.NewTool("configuration",
			"Resolved configuration, as fsledger check --effective shows it, or why it is not valid. Passwords "+
				"and webhook addresses are removed, but it holds mail addresses, commands and patterns.",
			config.AccessBackup, timed(configuration, configurationAnswer)),
	}
}

// timed gives a question a time limit, because the configuration and the sources may be on a filesystem that hangs.
func timed[Question any](
	configuration string,
	answer func(context.Context, string, Question) (any, error),
) func(context.Context, Question) (any, error) {
	return func(ctx context.Context, question Question) (any, error) {
		var reply any

		err := within(ctx, mcpTimeout, &reply, func(ctx context.Context) (any, error) {
			return answer(ctx, configuration, question)
		})

		return reply, err
	}
}

var errConfiguration = errors.New("the configuration is not valid; the tool configuration or fsledger check says why")

// loadUnquoted loads the configuration without its values in the error: the parser quotes the one it refuses, which
// may be a password. Errors of the system only name files.
func loadUnquoted(configuration string) (*config.Config, error) {
	cfg, err := config.Load(configuration)
	if err == nil {
		return cfg, nil
	}

	if _, system := errors.AsType[syscall.Errno](err); system {
		return nil, err
	}

	return nil, errConfiguration
}

type statusQuestion struct {
	Repository string `json:"repository,omitempty" jsonschema:"only this repository instead of all"`
}

type statusReply struct {
	Repositories []any `json:"repositories"`
}

func statusAnswer(_ context.Context, configuration string, question statusQuestion) (any, error) {
	cfg, err := loadUnquoted(configuration)
	if err != nil {
		return nil, err
	}

	names := cfg.Names()

	if question.Repository != "" {
		_, err = selectRepository(cfg, question.Repository)
		if err != nil {
			return nil, err
		}

		names = []string{question.Repository}
	}

	reply := statusReply{Repositories: make([]any, 0, len(names))}

	for _, name := range names {
		state, err := repositoryStatus(cfg, name)
		if err != nil {
			return nil, err
		}

		reply.Repositories = append(reply.Repositories, state)
	}

	return reply, nil
}

type noQuestion struct{}

type checkReply struct {
	Repositories map[string]checkedSources `json:"repositories,omitempty"`
	Valid        bool                      `json:"valid"`
}

type checkedSources struct {
	Missing []string `json:"missing,omitempty"`
	Skipped []string `json:"skipped,omitempty"`
	Present int      `json:"present"`
}

func checkAnswer(_ context.Context, configuration string, _ noQuestion) (any, error) {
	cfg, err := loadUnquoted(configuration)
	if errors.Is(err, errConfiguration) {
		return checkReply{Repositories: nil, Valid: false}, nil
	}

	if err != nil {
		return nil, err
	}

	err = checkConfiguration(cfg)
	if err != nil {
		return checkReply{Repositories: nil, Valid: false}, nil //nolint:nilerr // The answer is that it is not valid.
	}

	reply := checkReply{Repositories: make(map[string]checkedSources), Valid: true}
	for name, sources := range cfg.ResolveSources() {
		reply.Repositories[name] = checkedSources{
			Present: len(sources.Roots), Missing: sources.Missing, Skipped: sources.Skipped,
		}
	}

	return reply, nil
}

type historyQuestion struct {
	Repository string `json:"repository"      jsonschema:"a repository of type git"`
	Path       string `json:"path,omitempty"  jsonschema:"only commits that change this source file or directory"`
	Date       string `json:"date,omitempty"  jsonschema:"only commits at or before this date, as restore --date takes it"`
	Limit      int    `json:"limit,omitempty" jsonschema:"commits to return, from 1 to 100; 20 by default"`
}

// Set the default before decoding so an explicit zero still fails the range check.
// A pointer would also let the SDK accept null in the published schema.
func (question *historyQuestion) UnmarshalJSON(data []byte) error {
	type fields historyQuestion

	question.Limit = defaultCommits

	return fault.Wrap("decode history arguments", json.Unmarshal(data, (*fields)(question)))
}

type historyReply struct {
	Repository string             `json:"repository"`
	Commits    []gitrepo.Revision `json:"commits"`
}

func historyAnswer(ctx context.Context, configuration string, question historyQuestion) (any, error) {
	query := gitrepo.HistoryQuery{
		Before: time.Time{}, Path: "", Commits: question.Limit, Paths: maxCommitPaths,
	}

	if query.Commits < 1 || query.Commits > maxCommits {
		return nil, fault.New("limit must be from 1 to 100")
	}

	var err error

	if question.Date != "" {
		query.Before, err = parseRestoreDate(question.Date, time.Local) //nolint:gosmopolitan // As restore --date.
		if err != nil {
			return nil, err
		}

		// HistoryQuery uses Go's zero time for an omitted cutoff. An explicit
		// instant at the start of year one predates every Git commit.
		if query.Before.IsZero() {
			return nil, fault.New("no commit at or before " + query.Before.Format(time.RFC3339))
		}
	}

	if question.Path != "" {
		query.Path, err = mirror.Relative(path.Clean("/" + question.Path))
		if err != nil {
			return nil, err
		}
	}

	cfg, err := loadUnquoted(configuration)
	if err != nil {
		return nil, err
	}

	backend, err := recordedHistory(ctx, cfg, question.Repository)
	if err != nil {
		return nil, err
	}

	commits, err := backend.History(ctx, query)
	if err != nil {
		return nil, err
	}

	return historyReply{Repository: question.Repository, Commits: commits}, nil
}

func configurationAnswer(_ context.Context, configuration string, _ noQuestion) (any, error) {
	cfg, err := config.Load(configuration)
	if err != nil {
		return nil, err
	}

	err = checkConfiguration(cfg)
	if err != nil {
		return nil, err
	}

	// The names of the options are in the YAML tags.
	document, err := yaml.Marshal(effectiveConfiguration(cfg))
	if err != nil {
		return nil, fault.Wrap("encode effective configuration", err)
	}

	var reply map[string]any

	err = yaml.Unmarshal(document, &reply)

	return reply, fault.Wrap("decode effective configuration", err)
}
