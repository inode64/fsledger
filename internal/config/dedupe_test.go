package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/config"
)

const (
	pollingBackend = "watch: {backend: polling}"
	mixedTypes     = "separate fsledgerd"
	minFreeRange   = "min_free_percent must be between 0 and 99"
)

// loadDedupe loads a dedupe repository a beside repository b, with a Slack and an email notifier.
func loadDedupe(t *testing.T, main, other string) (*config.Config, error) {
	t.Helper()

	base := t.TempDir()
	path := writeConfiguration(t, base, mainFile, "paths: {repositories: [repos], notifiers: [notifiers]}\n"+main)
	writeConfiguration(t, base, "notifiers/ops.yaml", "type: slack\nurl: https://hooks.example.org/notify\n")
	writeConfiguration(t, base, "notifiers/mail.yaml",
		"to: [receiver@example.org]\ntype: email\ndsn: smtps://mail.example.org\nfrom: sender@example.org\n")
	writeConfiguration(t, base, "repos/a.yaml", "type: dedupe\npaths: [/srv/a]")
	writeConfiguration(t, base, "repos/b.yaml", other)

	return config.Load(path)
}

func TestDedupeConfigurationLoads(t *testing.T) {
	t.Parallel()

	cfg, err := loadDedupe(t, pollingBackend, "type: dedupe\npaths: [/srv/b]")
	if err != nil || cfg.Repositories["a"].Type != config.RepositoryDedupe {
		t.Fatal("dedupe configuration rejected", err)
	}
}

func TestDedupeMinimumFreeSpaceInherits(t *testing.T) {
	t.Parallel()

	cfg, err := loadDedupe(t, pollingBackend+"\ndedupe: {min_free_percent: 20}",
		"type: dedupe\npaths: [/srv/b]\ndedupe: {min_free_percent: 0}")
	if err != nil {
		t.Fatal(err)
	}

	for name, want := range map[string]int{"a": 20, "b": 0} {
		if got := cfg.ForRepository(name).Dedupe.MinFreePercent; got != want {
			t.Errorf("repository %s: min_free_percent %d, want %d", name, got, want)
		}
	}

	cfg, err = loadDedupe(t, pollingBackend, "type: dedupe\npaths: [/srv/b]")
	if err != nil || cfg.ForRepository("a").Dedupe.MinFreePercent != 10 {
		t.Fatal("default min_free_percent is not 10:", err)
	}
}

func TestDedupeRepositoriesRunApart(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name, main, other, rejection string
	}{
		{"mixed with db", pollingBackend, "type: db\npaths: [/srv/b]", mixedTypes},
		{"mixed with git", pollingBackend, "paths: [/srv/b]", mixedTypes},
		{"mixed with an event backend", "", "type: db\npaths: [/srv/b]", mixedTypes},
		{"event backend", "", "type: dedupe\npaths: [/srv/b]", "requires watch.backend polling"},
		{
			"repository backend", pollingBackend, "type: dedupe\npaths: [/srv/b]\nwatch: {backend: inotify}",
			"requires watch.backend polling",
		},
		{
			"notifications", pollingBackend, "type: dedupe\npaths: [/srv/b]\nnotifications: {use: [ops]}",
			"cannot use notifications",
		},
		{
			"suspicions", pollingBackend, "type: dedupe\npaths: [/srv/b]\nnotifications: {suspicious: {use: [ops]}}",
			"cannot use notifications",
		},
		{
			"reports", pollingBackend, "type: dedupe\npaths: [/srv/b]\nreports: {enabled: true, use: [mail]}",
			"cannot enable reports",
		},
		{"overlapping sources", pollingBackend, "type: dedupe\npaths: [/srv/a/b]", "overlap"},
		{
			"negative free space", pollingBackend + "\ndedupe: {min_free_percent: -1}", "type: dedupe\npaths: [/srv/b]",
			minFreeRange,
		},
		{"all free space", pollingBackend, "type: dedupe\npaths: [/srv/b]\ndedupe: {min_free_percent: 100}", minFreeRange},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			_, err := loadDedupe(t, testCase.main, testCase.other)
			if err == nil || !strings.Contains(err.Error(), testCase.rejection) {
				t.Fatalf("want rejection %q, got %v", testCase.rejection, err)
			}
		})
	}
}

// The installed example is a configuration of its own, holding dedupe repositories only.
func TestDedupeExampleLoads(t *testing.T) {
	t.Parallel()

	cfg, err := config.Load(filepath.Join("..", "..", "examples", "dedupe.yaml"))
	if err != nil || len(cfg.Repositories) == 0 {
		t.Fatal("dedupe example rejected", err)
	}

	for name, repo := range cfg.Repositories {
		if repo.Type != config.RepositoryDedupe {
			t.Errorf("example repository %s has type %s", name, repo.Type)
		}
	}
}
