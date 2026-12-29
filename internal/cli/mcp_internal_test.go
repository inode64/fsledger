package cli

import (
	"bufio"
	"encoding/json"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/daemon"
)

const (
	chatAddress = "https://chat.example.org/room"
	mcpMain     = "main.yaml"
	keeper      = "keeper"
	clientFlag  = "--client"
	history     = "history"
	status      = "status"
	gitName     = "system"
	dbName      = "web"
)

// writeMCPFixture configures a Git repository with one commit and a snapshot, and a DB one that never started.
func writeMCPFixture(t *testing.T) string {
	t.Helper()

	root := t.TempDir()

	snapshot, err := json.Marshal(daemon.Status{
		Repository: gitName, Type: config.RepositoryGit, Updated: time.Now(), Running: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	for name, contents := range map[string]string{
		mcpMain: "runtime: " + root + "/run\nstorage: {path: " + root + "/state}\n" +
			"paths: {repositories: [system.yaml, web.yaml], notifiers: [chat.yaml]}\n",
		"system.yaml":     "type: git\npaths: [" + root + "/source]\n",
		"web.yaml":        "type: db\npaths: [" + root + "/absent]\n",
		"chat.yaml":       "type: slack\nurl: " + chatAddress + "\n",
		config.MCPFile:    "clients:\n  viewer: {access: read}\n  keeper: {access: backup}\n",
		"run/system.json": string(snapshot),
		"source/file":     "contents",
	} {
		path := filepath.Join(root, name)

		err = os.MkdirAll(filepath.Dir(path), 0o700)
		if err == nil {
			err = os.WriteFile(path, []byte(contents), 0o600)
		}

		if err != nil {
			t.Fatal(err)
		}
	}

	cfg, err := config.Load(filepath.Join(root, mcpMain))
	if err != nil {
		t.Fatal(err)
	}

	mirror := gitBackend(cfg, gitName)

	_, err = mirror.Init(t.Context())
	if err == nil {
		err = os.WriteFile(filepath.Join(mirror.Path, "etc"), []byte("recorded"), 0o600)
	}

	if err == nil {
		_, err = mirror.Commit(t.Context(), "alice (1000): vi modified files")
	}

	if err != nil {
		t.Fatal(err)
	}

	return filepath.Join(root, mcpMain)
}

// mcpSession speaks the protocol line by line, as a client that shares no code with the server.
type mcpSession struct {
	requests  io.Writer
	responses *bufio.Reader
	last      int
}

func startMCP(t *testing.T, configuration, client string) *mcpSession {
	t.Helper()

	input, requests := io.Pipe()
	responses, output := io.Pipe()
	finished := make(chan error, 1)

	go func() {
		finished <- runMCP([]string{clientFlag, client, "-c", configuration}, input, output, io.Discard)
	}()

	t.Cleanup(func() {
		err := requests.Close()
		if err == nil {
			err = <-finished
		}

		if err != nil {
			t.Errorf("server ended with %v", err)
		}
	})

	session := &mcpSession{requests: requests, responses: bufio.NewReader(responses), last: 0}
	session.request(t, "initialize", `{"protocolVersion":"2025-11-25","capabilities":{},`+
		`"clientInfo":{"name":"test","version":"1"}}`)

	_, err := io.WriteString(requests, `{"jsonrpc":"2.0","method":"notifications/initialized"}`+"\n")
	if err != nil {
		t.Fatal(err)
	}

	return session
}

type mcpResult struct {
	StructuredContent map[string]any `json:"structuredContent"` //nolint:tagliatelle // The protocol names it.
	Tools             []struct {
		Meta map[string]string `json:"_meta"` //nolint:tagliatelle // The protocol names it.
		Name string            `json:"name"`
	} `json:"tools"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	IsError bool `json:"isError"` //nolint:tagliatelle // The protocol names it.
}

func (session *mcpSession) request(t *testing.T, method, parameters string) mcpResult {
	t.Helper()

	session.last++

	request, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": session.last, "method": method, "params": json.RawMessage(parameters),
	})
	if err != nil {
		t.Fatal(err)
	}

	_, err = session.requests.Write(append(request, '\n'))
	if err != nil {
		t.Fatal(err)
	}

	line, err := session.responses.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}

	var response struct {
		Error  any       `json:"error"`
		Result mcpResult `json:"result"`
		ID     int       `json:"id"`
	}

	err = json.Unmarshal(line, &response)
	if err != nil || response.Error != nil || response.ID != session.last {
		t.Fatalf("%s answered %s: %v", method, line, err)
	}

	return response.Result
}

// ask returns the text of the answer, which holds the same JSON as the structured one, or of the error.
func (session *mcpSession) ask(t *testing.T, tool, arguments string) (string, bool) {
	t.Helper()

	result := session.request(t, "tools/call", `{"name":"`+tool+`","arguments":`+arguments+`}`)
	if len(result.Content) != 1 || result.IsError == (result.StructuredContent != nil) {
		t.Fatalf("%s answered %+v", tool, result)
	}

	return result.Content[0].Text, !result.IsError
}

func TestMCPAnswersTheQuestionsOfTheCommandLine(t *testing.T) {
	t.Parallel()

	configuration := writeMCPFixture(t)
	session := startMCP(t, configuration, keeper)

	for _, scenario := range []struct {
		tool, arguments string
		want            []string
		answered        bool
	}{
		{status, `{}`, []string{`"repository":"system"`, `"running":true`, `"no status snapshot`}, true},
		{status, `{"repository":"web"}`, []string{`"repositories":[{"repository":"web","running":false`}, true},
		{status, `{"repository":"other"}`, []string{"select an existing repository"}, false},
		{status, `{"name":"web"}`, []string{"unexpected additional properties"}, false},
		{"check", `{}`, []string{`"system":{"present":1}`, `/absent"],"present":0}`, `"valid":true`}, true},
		{
			history, `{"repository":"system","path":"/etc"}`,
			[]string{`"changes":[{"path":"/etc","status":"A"}]`, `"summary":"alice (1000): vi modified files"`},
			true,
		},
		{history, `{"repository":"system","path":"/srv"}`, []string{`"commits":[]`}, true},
		{history, `{"repository":"system","date":"2020-01-01","limit":100}`, []string{`"commits":[]`}, true},
		{history, `{"repository":"system","date":"0001-01-01T00:00:00Z"}`, []string{"no commit at or before"}, false},
		{history, `{"repository":"system","date":"1969-12-31T23:59:59Z"}`, []string{"no commit at or before"}, false},
		{history, `{"repository":"system","limit":1}`, []string{`"changed":1`}, true},
		{history, `{"repository":"system","limit":null}`, []string{"validating"}, false},
		{history, `{"repository":"system","limit":0}`, []string{"from 1 to 100"}, false},
		{history, `{"repository":"system","limit":101}`, []string{"from 1 to 100"}, false},
		{history, `{"repository":"system","date":"--all"}`, []string{"YYYY-MM-DD"}, false},
		{history, `{"repository":"web"}`, []string{"its type is db"}, false},
		{history, `{}`, []string{"repository"}, false},
		{"configuration", `{}`, []string{`"url":"[redacted]"`, `"repositories":{"system":{`}, true},
	} {
		text, answered := session.ask(t, scenario.tool, scenario.arguments)
		if answered != scenario.answered {
			t.Errorf("%s %s answered %s", scenario.tool, scenario.arguments, text)
		}

		for _, want := range scenario.want {
			if !strings.Contains(text, want) {
				t.Errorf("%s %s without %q: %s", scenario.tool, scenario.arguments, want, text)
			}
		}

		if strings.Contains(text, chatAddress) {
			t.Errorf("%s shows the webhook", scenario.tool)
		}
	}
}

// The level read never shows a value of the configuration, not even one that makes it invalid.
func TestMCPReadLevelHidesTheConfiguration(t *testing.T) {
	t.Parallel()

	const secret = "s3cret"

	configuration := writeMCPFixture(t)
	viewer, maintainer := startMCP(t, configuration, "viewer"), startMCP(t, configuration, keeper)

	levels := make(map[string]string)
	for _, tool := range maintainer.request(t, "tools/list", `{}`).Tools {
		levels[tool.Name] = tool.Meta["io.github.inode64/access"]
	}

	read := string(config.AccessRead)

	want := map[string]string{status: read, commandCheck: read, history: read, "configuration": "backup"}
	if !maps.Equal(levels, want) {
		t.Errorf("tools %v; want %v", levels, want)
	}

	if offered := len(viewer.request(t, "tools/list", `{}`).Tools); offered != len(want)-1 {
		t.Errorf("%d tools for the level read", offered)
	}

	err := os.WriteFile(filepath.Join(filepath.Dir(configuration), "web.yaml"), []byte("paths: "+secret+"\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	text, answered := viewer.ask(t, "check", `{}`)
	if !answered || text != `{"valid":false}` {
		t.Errorf("check of an invalid configuration: %s", text)
	}

	text, answered = viewer.ask(t, status, `{}`)
	if answered || text != errConfiguration.Error() {
		t.Errorf("status with an invalid configuration: %s", text)
	}

	text, answered = maintainer.ask(t, "configuration", `{}`)
	if answered || !strings.Contains(text, secret) {
		t.Errorf("reason of an invalid configuration: %s", text)
	}
}

func TestMCPNeedsAClientOfTheFile(t *testing.T) {
	t.Parallel()

	configuration := writeMCPFixture(t)

	for _, arguments := range [][]string{
		{"-c", configuration},
		{"-c", configuration, clientFlag, "stranger"},
		{"-c", configuration, clientFlag, keeper, status},
	} {
		var output strings.Builder

		err := runMCP(arguments, io.NopCloser(strings.NewReader("")), &output, io.Discard)
		if err == nil || output.Len() != 0 {
			t.Errorf("%v: error %v, output %q", arguments, err, output.String())
		}
	}
}
