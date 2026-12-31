package aisummary

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/inode64/fsledger/internal/catalog"
	"github.com/inode64/fsledger/internal/config"
	"github.com/inode64/fsledger/internal/redact"
)

const (
	primaryName  = "primary"
	fallbackName = "fallback"
)

//nolint:gocognit,funlen // One mock lifecycle verifies filtering, redaction, cooldown and immutable evidence.
func TestReportMetadataSelectionAndFallbackRedaction(t *testing.T) {
	t.Parallel()

	var failures atomic.Int32

	first := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		failures.Add(1)
		writer.WriteHeader(http.StatusServiceUnavailable)
	}))
	t.Cleanup(first.Close)

	bodies := make(chan string, 2)
	second := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		body, err := io.ReadAll(request.Body)
		if err != nil {
			t.Error(err)
		}

		bodies <- string(body)

		writeReply(t, writer, openAIReply)
	}))
	t.Cleanup(second.Close)
	primary, fallback := testProfile(first.URL), testProfile(second.URL)
	primary.Redact = []redact.Rule{{Pattern: "secret\nname", Replacement: "[MASKED]"}}
	fallback.Redact = []redact.Rule{{Pattern: "second-secret", Replacement: "[OTHER]"}}
	manager := New(map[string]config.AIProfile{primaryName: primary, fallbackName: fallback})
	settings := config.ReportAI{
		Enabled:  true,
		Input:    metadataFixture,
		Profiles: []string{primaryName, fallbackName},
		Include:  []string{"/etc/**"},
	}

	session, err := manager.ReportSession(settings)
	if err != nil {
		t.Fatal(err)
	}

	items := []catalog.ReportItem{
		{Detail: catalog.Detail{
			Path: []byte("/etc/secret\nname/second-secret"), Kind: "modified", Actor: "private command",
			Fields:   []catalog.FieldChange{{Field: "hash", Before: "private value", After: "another private value"}},
			ChangeID: "", Observed: 0,
			BackdatedBy: 0,
			Suspicions:  nil,
		}, Head: "", Deferred: true},
		{Detail: catalog.Detail{
			Path: []byte("/excluded/private-path"), Kind: "added", Actor: "", Fields: nil,
			ChangeID: "", Observed: 0,
			BackdatedBy: 0,
			Suspicions:  nil,
		}, Head: "", Deferred: false},
	}
	for range 2 {
		summary, status := session.SummarizeReport(t.Context(), items)
		if summary == "" || status != "summarized:"+fallbackName {
			t.Fatal(summary, status)
		}

		body := <-bodies
		for _, forbidden := range []string{"secret", "private", "another", "excluded"} {
			if strings.Contains(body, forbidden) {
				t.Fatal("metadata leaked", forbidden, body)
			}
		}

		if !strings.Contains(body, "[MASKED]") || !strings.Contains(body, "[OTHER]") {
			t.Fatal("redaction missing", body)
		}
	}

	if failures.Load() != 1 || string(items[0].Detail.Path) != "/etc/secret\nname/second-secret" {
		t.Fatal("provider not cooled down or evidence mutated")
	}
}

func TestReportInputCountsOnlySeparatorsBetweenRecords(t *testing.T) {
	t.Parallel()

	var item catalog.ReportItem

	item.Detail.Path = []byte("/config")
	item.Detail.Kind = "added"
	items := []catalog.ReportItem{item, item}

	data, err := widestSession(t).reportRecord(item)
	if err != nil {
		t.Fatal(err)
	}

	one := string(data)
	two := one + "\n" + one

	for limit, want := range map[int]string{
		len(one) - 1: "", len(one): one, len(two) - 1: one, len(two): two,
	} {
		primary := testProfile("https://unused.invalid")
		fallback := primary
		fallback.MaxDiffBytes = limit
		manager := New(map[string]config.AIProfile{primaryName: primary, fallbackName: fallback})
		session := testSession(t, manager, primaryName, fallbackName)

		if got := session.reportInput(items); got != want {
			t.Errorf("limit %d: got %q, want %q", limit, got, want)
		}
	}
}

func TestReportEmptySelectionDoesNotCallProvider(t *testing.T) {
	t.Parallel()

	session, err := New(
		nil,
	).ReportSession(config.ReportAI{Profiles: nil, Include: nil, Input: metadataFixture, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}

	summary, status := session.SummarizeReport(t.Context(), nil)
	if summary != "" || status != "no-selected-metadata" {
		t.Fatal(summary, status)
	}
}

// Report selection follows ia_include: a trailing slash selects a directory's contents.
func TestReportSelectionNormalizesLikeCommitSelection(t *testing.T) {
	t.Parallel()

	session, err := New(nil).ReportSession(
		config.ReportAI{Profiles: nil, Include: []string{"//etc/ssh/"}, Input: metadataFixture, Enabled: true},
	)
	if err != nil {
		t.Fatal(err)
	}

	if !session.selected("/etc/ssh/sshd_config") || session.selected("/etc/hosts") {
		t.Fatal("report selection differs from commit selection", session.include)
	}
}

func TestReportInputHonorsProfilesAboveDefault(t *testing.T) {
	t.Parallel()

	primary := testProfile("https://unused.invalid")
	primary.MaxDiffBytes = 2 * config.DefaultAIDiffBytes
	session := testSession(t, New(map[string]config.AIProfile{primaryName: primary}), primaryName)

	items := make([]catalog.ReportItem, maxFiles)
	for index := range items {
		items[index].Detail.Path = []byte("/config")
		items[index].Detail.Fields = []catalog.FieldChange{
			{Field: strings.Repeat("x", config.DefaultAIDiffBytes/maxFiles), Before: "", After: ""},
		}
	}

	size := len(session.reportInput(items))
	if size <= config.DefaultAIDiffBytes || size > primary.MaxDiffBytes {
		t.Fatal("configured report budget was ignored", size)
	}
}
