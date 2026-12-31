package config_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/config"
)

func TestFilterInheritance(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	main := writeConfiguration(t, root, mainFile, `paths: {repositories: [repos]}
notifications: {ignore: [{users: ['uid:1']}]}
commit: {defer: [{paths: ['/data/cache/**']}]}`)
	writeConfiguration(t, root, "repos/inherited.yaml", "paths: [/one]")
	writeConfiguration(t, root, "repos/replaced.yaml", `paths: [/two]
notifications: {ignore: [{users: ['uid:2'], command_regex: ['php','cron']}]}
commit: {defer: [{users: ['uid:3']}]}`)
	writeConfiguration(t, root, "repos/disabled.yaml", `paths: [/three]
notifications: {ignore: []}
commit: {defer: []}`)

	cfg, err := config.Load(main)
	if err != nil {
		t.Fatal(err)
	}

	inherited := cfg.ForRepository("inherited")
	replaced := cfg.ForRepository("replaced")
	disabled := cfg.ForRepository("disabled")

	if inherited.Notifications.Ignore[0].Users[0] != "uid:1" || inherited.Commit.Defer[0].Paths[0] != "/data/cache/**" {
		t.Fatal("lost inheritance")
	}

	if replaced.Notifications.Ignore[0].Users[0] != "uid:2" || replaced.Commit.Defer[0].Users[0] != "uid:3" {
		t.Fatal("lost override")
	}

	if len(disabled.Notifications.Ignore) != 0 || len(disabled.Commit.Defer) != 0 {
		t.Fatal("empty list failed to disable")
	}

	if cfg.Notifications.Ignore[0].Users[0] != "uid:1" {
		t.Fatal("repository mutated global rule")
	}
}

// A repository that sets its own alerts keeps the global inspection, which only an empty list turns off.
func TestSuspiciousInheritance(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	main := writeConfiguration(t, root, mainFile, `paths: {repositories: [repos], notifiers: [notifiers]}
notifications: {suspicious: {use: [ops], ignore: [{paths: ['/one/known.php']}]}}`)
	writeConfiguration(t, root, "notifiers/ops.yaml", "type: slack\nurl: https://hooks.example.org/notify\n")
	writeConfiguration(t, root, "repos/inherited.yaml", "paths: [/one]\nnotifications: {use: [ops], ignore: []}")
	writeConfiguration(t, root, "repos/disabled.yaml", "paths: [/two]\nnotifications: {suspicious: {use: []}}")

	cfg, err := config.Load(main)
	if err != nil {
		t.Fatal(err)
	}

	inherited := cfg.ForRepository("inherited").Notifications.Suspicious
	if len(inherited.Use) != 1 || len(inherited.Ignore) != 1 {
		t.Fatal("lost inheritance", inherited)
	}

	if disabled := cfg.ForRepository("disabled").Notifications.Suspicious; len(disabled.Use) != 0 {
		t.Fatal("empty list failed to disable", disabled)
	}
}

func TestKnownFileRequiresExplicitMode(t *testing.T) {
	t.Parallel()

	rule := "notifications:\n  ignore_known_files:\n    - paths: [/data/placeholder]\n      sha256: " +
		strings.Repeat("a", 64) + "\n      "

	for _, field := range []string{"", "mode: null", "mode: 0\n      typo: true", "mode: 0\n      mode: 0644"} {
		_, err := config.Parse(strings.NewReader(rule + field))
		if err == nil {
			t.Errorf("accepted invalid known file rule with %q", field)
		}
	}

	for field, want := range map[string]uint32{"mode: 0000": 0, "mode: 0644": 0o644, "<<: {mode: 04755}": 0o4755} {
		cfg, err := config.Parse(strings.NewReader(rule + field))
		if err != nil {
			t.Fatal(field, err)
		}

		rules := cfg.Notifications.IgnoreKnownFiles
		if len(rules) != 1 || rules[0].Mode != want {
			t.Errorf("%s: got %+v, want mode %04o", field, rules, want)
		}
	}
}

func TestSuspiciousRejections(t *testing.T) {
	t.Parallel()

	for _, test := range []struct{ suspicious, rejection string }{
		{"{use: [missing]}", "unknown notifier"},
		{"{use: [ops, ops]}", "duplicate notifier"},
		{"{ignore: [{}]}", "empty"},
		{"{ignore: [{command_regex: ['(']}]}", "missing closing"},
	} {
		_, err := loadDedupe(t, pollingBackend+"\nnotifications: {suspicious: "+test.suspicious+"}",
			"type: dedupe\npaths: [/srv/b]")
		if err == nil || !strings.Contains(err.Error(), test.rejection) {
			t.Errorf("%s: want rejection %q, got %v", test.suspicious, test.rejection, err)
		}
	}
}

func TestStateSubtreesAreProtected(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	main := writeConfiguration(t, root, mainFile, `runtime: /var/runtime
paths: {repositories: [repos]}
storage: {path: '/var/state[1]'}
`)
	writeConfiguration(t, root, "repos/one.yaml", "paths: [/var]")
	writeConfiguration(t, root, "repos/two.yaml", "paths: [/etc]\nstorage: {path: /var/other-state}")

	cfg, err := config.Load(main)
	if err != nil {
		t.Fatal(err)
	}

	matcher, err := cfg.Matcher("one")
	if err != nil {
		t.Fatal(err)
	}

	protected := []string{
		"/var/state[1]",
		"/var/state[1]/one/catalog.pebble/CURRENT",
		"/var/other-state/two/.git/index",
		"/var/runtime/one.json",
	}
	for _, path := range protected {
		if !matcher.Match(path) {
			t.Fatal("state is observable", path)
		}
	}

	for _, path := range []string{"/var/state1/source", "/var/state[1]-sibling/source"} {
		if matcher.Match(path) {
			t.Fatal("literal boundary lost", path)
		}
	}

	writeConfiguration(t, root, "repos/one.yaml", "paths: ['/var/state[1]/source']")

	_, err = config.Load(filepath.Join(root, mainFile))
	if err == nil {
		t.Fatal("source inside state accepted")
	}
}
