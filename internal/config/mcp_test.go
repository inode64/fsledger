package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/inode64/fsledger/internal/config"
)

func TestMCPAccessComesFromTheFileNextToTheConfiguration(t *testing.T) {
	t.Parallel()

	for _, testCase := range []struct {
		name, clients, want, failure string
	}{
		{"named client", "clients: {viewer: {access: read}, keeper: {access: admin}}", "read", ""},
		{"unnamed client", "clients: {keeper: {access: admin}}", "", "names no client viewer"},
		{"no clients", "clients: {}", "", "names no client viewer"},
		{"another client without access", "clients: {viewer: {access: read}, keeper: {}}", "", "client keeper must be"},
		{"unknown level", "clients: {viewer: {access: Read}}", "", "client viewer must be"},
		{"misspelled field", "clients: {viewer: {access: read, acces: admin}}", "", "acces"},
		{"repeated client", "clients:\n  viewer: {access: read}\n  viewer: {access: admin}", "", "already defined"},
		{"no file", "", "", "no such file"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			t.Parallel()

			access, err := config.MCPAccess(writeMCPClients(t, testCase.clients), "viewer")

			failure := ""
			if err != nil {
				failure = err.Error()
			}

			if string(access) != testCase.want || (failure == "") != (testCase.failure == "") ||
				!strings.Contains(failure, testCase.failure) {
				t.Fatalf("access %q, error %q; want %q and %q", access, failure, testCase.want, testCase.failure)
			}
		})
	}
}

// writeMCPClients writes a main configuration file, with clients next to it unless empty, and returns its path.
func writeMCPClients(t *testing.T, clients string) string {
	t.Helper()

	root := t.TempDir()
	main := filepath.Join(root, "fsledger.yaml")

	err := os.WriteFile(main, []byte("{}\n"), 0o600)
	if err == nil && clients != "" {
		err = os.WriteFile(filepath.Join(root, config.MCPFile), []byte(clients+"\n"), 0o600)
	}

	if err != nil {
		t.Fatal(err)
	}

	return main
}

func TestExampleServesNobody(t *testing.T) {
	t.Parallel()

	_, err := config.MCPAccess(filepath.Join("..", "..", "examples", "fsledger.yaml"), "viewer")
	if err == nil || !strings.Contains(err.Error(), "names no client viewer") {
		t.Fatalf("example answered with %v", err)
	}
}

func TestAccessLevelsIncludeThePreviousOnes(t *testing.T) {
	t.Parallel()

	levels := []config.Access{config.AccessRead, config.AccessBackup, config.AccessWrite, config.AccessAdmin}
	for owned, access := range levels {
		for needed, level := range levels {
			if access.Reaches(level) != (owned >= needed) {
				t.Errorf("%s reaches %s: %v", access, level, access.Reaches(level))
			}
		}
	}

	if config.Access("").Reaches(config.AccessRead) {
		t.Error("no access reaches read")
	}
}

func TestAccessRejectsUnknownRequirements(t *testing.T) {
	t.Parallel()

	for _, access := range []config.Access{"", "invalid", config.AccessRead, config.AccessAdmin} {
		for _, level := range []config.Access{"", "invalid"} {
			if access.Reaches(level) {
				t.Errorf("%q reached invalid level %q", access, level)
			}
		}
	}
}
