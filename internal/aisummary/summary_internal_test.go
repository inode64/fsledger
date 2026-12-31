package aisummary

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/inode64/fsledger/internal/config"
	gitrepo "github.com/inode64/fsledger/internal/git"
	"github.com/inode64/fsledger/internal/redact"
)

func stagedFixture(t *testing.T) (*gitrepo.Repository, map[string]string) {
	t.Helper()

	return stagedTexts(t, "TOKEN=secret-before\nVALUE=one\n", "TOKEN=secret-after\nVALUE=two\n")
}

func stagedTexts(t *testing.T, before, after string) (*gitrepo.Repository, map[string]string) {
	t.Helper()
	repository := &gitrepo.Repository{Path: t.TempDir(), Host: "ai-test", Timeout: 3 * time.Second}

	_, err := repository.Init(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(repository.Path, "config")

	err = os.WriteFile(path, []byte(before), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	_, err = repository.Commit(t.Context(), "initial")
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(path, []byte(after), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	err = repository.Stage(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}

	versions, err := repository.StagedVersions(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	return repository, versions
}

func TestMaskedPatchPreservesTextBoundaries(t *testing.T) {
	t.Parallel()

	for _, fixture := range []struct{ name, before, after, want string }{
		{"empty before", "", "added\n", "+added\n"},
		{"empty after", "removed\n", "", "-removed\n"},
		{"unicode", "valor=mañana\n", "valor=árbol🌳\n", "-valor=mañana\n+valor=árbol🌳\n"},
		{"no final newline", "old", "new", "-old\n\\ No newline at end of file\n+new\n"},
		{"newline only", "value", "value\n", "-value\n\\ No newline at end of file\n+value\n"},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			repo, versions := stagedTexts(t, fixture.before, fixture.after)

			masker, err := redact.Compile(nil)
			if err != nil {
				t.Fatal(err)
			}

			patch, hidden, unchanged, err := maskedPatch(t.Context(), repo, "/config", versions["/config"], masker)
			if err != nil || hidden || unchanged || !strings.Contains(patch, fixture.want) {
				t.Fatalf("patch = %q, hidden = %v, unchanged = %v, error = %v", patch, hidden, unchanged, err)
			}
		})
	}
}

func testProfile(endpoint string) config.AIProfile {
	return config.AIProfile{
		Provider: compatibleProvider, Endpoint: endpoint, Model: "summary-test",
		APIKeyEnv: "", Redact: nil, Timeout: 3 * time.Second, MaxDiffBytes: config.DefaultAIDiffBytes,
	}
}

func testSession(t *testing.T, manager *Manager, names ...string) *Session {
	t.Helper()

	var selection config.Repository

	selection.IACommit = names
	selection.IAInclude = []string{"/config"}

	session, err := manager.Session(&selection)
	if err != nil {
		t.Fatal(err)
	}

	return session
}

func TestFallbackRetainsRedactionAndCoolsDown(t *testing.T) {
	t.Parallel()
	repo, versions := stagedFixture(t)

	var failures, successes atomic.Int32

	first := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		failures.Add(1)
		writer.WriteHeader(http.StatusTooManyRequests)
	}))
	defer first.Close()

	bodies := make(chan string, 2)

	second := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		successes.Add(1)

		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		bodies <- string(body)

		writeReply(t, writer, openAIReply)
	}))
	defer second.Close()

	primary := testProfile(first.URL)
	primary.Redact = []redact.Rule{{Pattern: `(?m)^(TOKEN=).*$`, Replacement: `${1}[OCULTO]`}}
	manager := New(map[string]config.AIProfile{"first": primary, "second": testProfile(second.URL)})

	session := testSession(t, manager, "first", "second")
	for range 2 {
		text, status := session.Summarize(t.Context(), repo, versions)
		if text == "" || status != "summarized:second" {
			t.Fatal(text, status)
		}

		body := <-bodies
		if strings.Contains(body, "secret-before") || strings.Contains(body, "secret-after") ||
			!strings.Contains(body, "[OCULTO]") {
			t.Fatal("fallback lost primary redaction")
		}
	}

	if failures.Load() != 1 || successes.Load() != 2 {
		t.Fatal("cooldown not respected")
	}
}

// No later provider remains to notice that the last one used up its time.
func TestLastProviderTimeoutIsReported(t *testing.T) {
	t.Parallel()

	repo, versions := stagedFixture(t)

	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		_, err := io.Copy(io.Discard, request.Body)
		if err != nil {
			t.Error(err)
		}

		<-request.Context().Done()
	}))
	defer server.Close()

	stalled := testProfile(server.URL)
	stalled.Timeout = 200 * time.Millisecond
	session := testSession(t, New(map[string]config.AIProfile{"stalled": stalled}), "stalled")

	text, status := session.Summarize(t.Context(), repo, versions)
	if text != "" || status != statusTimeout {
		t.Fatal(text, status)
	}
}

func TestLocalPreparationFailureDoesNotCoolDownProviders(t *testing.T) {
	t.Parallel()
	repo, versions := stagedFixture(t)
	original := repo.Path

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writeReply(t, writer, openAIReply)
	}))
	defer server.Close()

	manager := New(map[string]config.AIProfile{"first": testProfile(server.URL), "second": testProfile(server.URL)})
	session := testSession(t, manager, "first", "second")
	repo.Path = filepath.Join(t.TempDir(), "missing")

	text, status := session.Summarize(t.Context(), repo, versions)
	if text != "" || status != "unavailable" || len(session.cooldowns) != 0 {
		t.Fatal("local Git failure cooled down providers", text, status, session.cooldowns)
	}

	repo.Path = original

	text, status = session.Summarize(t.Context(), repo, versions)
	if text == "" || status != "summarized:first" {
		t.Fatal("provider remained unavailable after local recovery", text, status)
	}
}

func TestCoolingProvidersSkipPreparation(t *testing.T) {
	t.Parallel()
	repo, versions := stagedFixture(t)

	var requests atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		writeReply(t, writer, openAIReply)
	}))
	defer server.Close()

	const cooling, available = "cooling", "available"

	manager := New(map[string]config.AIProfile{cooling: testProfile(server.URL), available: testProfile(server.URL)})
	session := testSession(t, manager, cooling, available)

	for _, name := range session.names {
		session.cooldowns[name] = time.Now().Add(cooldown)
	}

	// A full budget would answer busy: unavailable proves no slot was taken and nothing was prepared.
	for range maxConcurrent {
		manager.slots <- struct{}{}
	}

	text, status := session.Summarize(t.Context(), repo, versions)
	if text != "" || status != statusUnavailable || requests.Load() != 0 {
		t.Fatal("cooling providers still prepared a summary", text, status, requests.Load())
	}

	for range maxConcurrent {
		<-manager.slots
	}

	delete(session.cooldowns, available)

	text, status = session.Summarize(t.Context(), repo, versions)
	if text == "" || status != "summarized:"+available || requests.Load() != 1 {
		t.Fatal("an available provider was skipped", text, status, requests.Load())
	}
}

func TestTotalBudgetFollowsTheLongestTimeout(t *testing.T) {
	t.Parallel()

	const short, long = "short", "long"

	slow := testProfile("https://ai.example/v1")
	slow.Timeout = 20 * time.Second
	manager := New(map[string]config.AIProfile{short: testProfile("https://ai.example/v1"), long: slow})

	for _, fixture := range []struct {
		names []string
		want  time.Duration
	}{
		{[]string{short}, config.DefaultAITimeout},
		{[]string{short, long}, slow.Timeout},
	} {
		ctx, release := testSession(t, manager, fixture.names...).acquire(t.Context())

		deadline, bounded := ctx.Deadline()
		if left := time.Until(deadline); !bounded || left > fixture.want || left < fixture.want-time.Second {
			t.Errorf("%v: %s left, want %s", fixture.names, left, fixture.want)
		}

		release()
	}
}

func TestConcurrentBudgetSkipsWithoutBlockingCommit(t *testing.T) {
	t.Parallel()
	repo, versions := stagedFixture(t)
	entered := make(chan struct{}, 2)
	release := make(chan struct{}, 2)

	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		entered <- struct{}{}

		select {
		case <-release:
		case <-request.Context().Done():
		}

		writeReply(t, writer, openAIReply)
	}))
	defer server.Close()
	// Release handlers before closing the server even when an assertion fails.
	defer close(release)

	manager := New(map[string]config.AIProfile{"local": testProfile(server.URL)})
	completed := make(chan string, 2)

	for range 2 {
		session := testSession(t, manager, "local")
		go func() {
			_, status := session.Summarize(t.Context(), repo, versions)
			completed <- status
		}()
	}

	for range 2 {
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			t.Fatal("requests failed to enter")
		}
	}

	third := testSession(t, manager, "local")

	text, status := third.Summarize(t.Context(), repo, versions)
	if text != "" || status != "busy" {
		t.Fatal("concurrency budget not enforced", text, status)
	}

	release <- struct{}{}

	release <- struct{}{}

	for range 2 {
		if status = <-completed; status != "summarized:local" {
			t.Fatal("active summary failed", status)
		}
	}

	if len(manager.slots) != 0 {
		t.Fatal("budget not released")
	}
}

func TestIncludesHaveNoImplicitSelections(t *testing.T) {
	t.Parallel()

	session, err := includeSession("/etc/*.conf")
	if err != nil {
		t.Fatal(err)
	}

	for _, path := range []string{
		"/etc/file.conf/secret", "/private/.git/config", "/etc/secret.key", "/other/../etc/file.conf",
	} {
		if session.selected(path) {
			t.Fatal("unselected path permitted", path)
		}
	}

	if !session.selected("/etc/file.conf") {
		t.Fatal("selected path omitted")
	}
}

// includeSession compiles one ia_include pattern as the daemon does; no provider is called.
func includeSession(pattern string) (*Session, error) {
	var selection config.Repository

	selection.IACommit = []string{"summary"}
	selection.IAInclude = []string{pattern}

	return New(nil).Session(&selection)
}

func TestIncludesNormalizeAsExclusions(t *testing.T) {
	t.Parallel()

	for pattern, paths := range map[string]map[string]bool{
		// A trailing slash names a directory: what it holds is selected, as with "/**".
		"/etc/":        {"/etc/hosts": true, "/etc/ssh/sshd_config": true, "/etcetera/hosts": false},
		"/etc/nginx*/": {"/etc/nginx": true, "/etc/nginx-main/config": true, "/etc/other": false},
		"//etc//app/":  {"/etc/app/app.conf": true, "/etc/app/conf.d/a.conf": true, "/etc/application/a": false},
		"/**/conf.d/":  {"/etc/conf.d/net": true, "/etc/nginx/conf.d/x.conf": true, "/etc/conf.d.bak/net": false},
		"/srv//a.conf": {"/srv/a.conf": true, "/srv/a.conf/b": false},
		// Clean patterns keep selecting only the paths they match.
		"/etc":        {"/etc/hosts": false},
		"/etc/*.conf": {"/etc/file.conf": true, "/etc/file.conf/secret": false, "/etc/ssh/a.conf": false},
	} {
		session, err := includeSession(pattern)
		if err != nil {
			t.Fatalf("%q rejected: %v", pattern, err)
		}

		for path, want := range paths {
			if session.selected(path) != want {
				t.Errorf("%q on %q: selected=%v, want %v", pattern, path, !want, want)
			}
		}
	}

	// Relative and dot patterns stay rejected rather than selecting anything.
	for _, pattern := range []string{"**/conf.d/", "/etc/../shadow", "/etc/./"} {
		_, err := includeSession(pattern)
		if err == nil {
			t.Errorf("%q accepted", pattern)
		}
	}
}

func TestOmittedPatchesProduceLocalSummary(t *testing.T) {
	t.Parallel()
	session := testSession(t, New(map[string]config.AIProfile{"local": testProfile("https://unused.invalid")}), "local")
	patches := &preparedPatches{
		patches: []preparedPatch{{text: strings.Repeat("x", config.DefaultAIDiffBytes), masked: false}},
		omitted: 0,
	}

	text, status, err := session.attempt(t.Context(), "local", patches)
	if err != nil || status != "omitted" || !strings.Contains(text, "1 archivos autorizados omitidos") {
		t.Fatal("omitted diff was presented as unchanged", text, status, err)
	}

	patches.patches = []preparedPatch{{text: "visible", masked: false}, {text: "", masked: true}}

	bounded := patches.bounded(config.DefaultAIDiffBytes)
	if !strings.Contains(bounded.result(), "1 archivos autorizados omitidos") {
		t.Fatal("hidden change omitted from partial summary")
	}
}
