package mcpserver

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/fault"
)

const (
	readTool   = "state"
	backupTool = "contents"
	nameField  = "name"
	webName    = "web"
)

type question struct {
	Name string `json:"name,omitempty" jsonschema:"a name"`
}

// connect serves a tool of the level read, which gives back its argument, and one of the level backup.
func connect(t *testing.T, access func() (config.Access, error)) *mcp.ClientSession {
	t.Helper()

	echo := func(_ context.Context, asked question) (any, error) {
		return map[string]any{nameField: asked.Name}, nil
	}

	server, err := newServer(access, []Tool{
		NewTool(readTool, "Names.", config.AccessRead, echo),
		NewTool(backupTool, "Contents.", config.AccessBackup, echo),
	})
	if err != nil {
		t.Fatal(err)
	}

	serverSide, clientSide := mcp.NewInMemoryTransports()

	served, err := server.Connect(t.Context(), serverSide, nil)
	if err != nil {
		t.Fatal(err)
	}

	implementation := new(mcp.Implementation)
	implementation.Name, implementation.Version = "test", "1"

	client, err := mcp.NewClient(implementation, nil).Connect(t.Context(), clientSide, nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		closeErr := client.Close()
		if closeErr == nil {
			closeErr = served.Wait()
		}

		if closeErr != nil {
			t.Error(closeErr)
		}
	})

	return client
}

// call returns the structured answer of a tool, or the text of its error.
func call(t *testing.T, client *mcp.ClientSession, name string, arguments map[string]any) (map[string]any, string) {
	t.Helper()

	parameters := new(mcp.CallToolParams)
	parameters.Name, parameters.Arguments = name, arguments

	result, err := client.CallTool(t.Context(), parameters)
	if err != nil {
		return nil, err.Error()
	}

	text, isText := result.Content[0].(*mcp.TextContent)
	if !isText {
		t.Fatalf("content is %T", result.Content[0])
	}

	if result.IsError {
		return nil, text.Text
	}

	answer, isObject := result.StructuredContent.(map[string]any)
	if !isObject {
		t.Fatalf("structured content is %T", result.StructuredContent)
	}

	return answer, ""
}

func TestAccessSelectsTheToolsAndTheirMetadata(t *testing.T) {
	t.Parallel()

	only := map[string]any{readTool: "read"}
	both := map[string]any{readTool: "read", backupTool: "backup"}

	for access, want := range map[config.Access]map[string]any{
		config.AccessRead:   only,
		config.AccessBackup: both,
		config.AccessWrite:  both,
		config.AccessAdmin:  both,
	} {
		listed, err := connect(t, func() (config.Access, error) { return access, nil }).ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}

		levels := make(map[string]any)

		for _, tool := range listed.Tools {
			levels[tool.Name] = tool.Meta["io.github.inode64/access"]

			if !tool.Annotations.ReadOnlyHint {
				t.Errorf("%s is not read-only", tool.Name)
			}
		}

		if !maps.Equal(levels, want) {
			t.Errorf("%s offers %v; want %v", access, levels, want)
		}
	}
}

func TestCallsAreRefused(t *testing.T) {
	t.Parallel()

	access, revoked := config.AccessBackup, error(nil)
	client := connect(t, func() (config.Access, error) { return access, revoked })

	answer, failure := call(t, client, readTool, map[string]any{nameField: webName})
	if failure != "" || answer[nameField] != webName {
		t.Fatalf("answer %v, error %q", answer, failure)
	}

	for _, arguments := range []map[string]any{{"other": webName}, {"Name": webName}, {nameField: 1}} {
		answer, failure = call(t, client, readTool, arguments)
		if !strings.Contains(failure, "arguments") {
			t.Errorf("%v accepted: answer %v, error %q", arguments, answer, failure)
		}
	}

	// The access is read again for every call: a lower one applies to a session already open.
	access = config.AccessRead

	_, failure = call(t, client, backupTool, nil)
	if !strings.Contains(failure, "needs the access level backup") {
		t.Errorf("backup tool with the level read: %q", failure)
	}

	revoked = fault.New("no client")

	_, failure = call(t, client, readTool, nil)
	if failure != "no client" {
		t.Errorf("revoked client: %q", failure)
	}

	_, err := newServer(func() (config.Access, error) { return "", revoked }, nil)
	if err == nil {
		t.Error("served a client without access")
	}
}

func TestAnswersAreBounded(t *testing.T) {
	t.Parallel()

	const nanoseconds = 1_798_121_871_387_810_123

	names := slices.Repeat([]string{webName}, maxItems+1)

	answer, err := bounded(map[string]any{
		"short":  "ñ",
		"time":   nanoseconds,
		"names":  names,
		"nested": map[string]any{"text": strings.Repeat("ñ", maxText)},
	})
	if err != nil {
		t.Fatal(err)
	}

	encoded, err := json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}

	for part, want := range map[string]int{
		webName: maxItems, "ñ": 1 + maxText/len("ñ"), `"time":1798121871387810123`: 1, `"truncated":true`: 1,
	} {
		if count := strings.Count(string(encoded), part); count != want {
			t.Errorf("%d of %q in the answer; want %d: %s", count, part, want, encoded)
		}
	}

	answer, err = bounded(map[string]any{"names": names[:maxItems]})
	if err != nil || len(answer) != 1 {
		t.Errorf("complete answer %v, error %v", answer, err)
	}

	long := slices.Repeat([]string{strings.Repeat("a", maxText)}, maxItems)

	_, err = bounded(map[string]any{"long": long})
	if err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("answer above the limit: %v", err)
	}
}
