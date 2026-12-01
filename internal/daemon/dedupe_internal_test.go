package daemon

import "testing"

func TestOnlyDedupeRepositoriesDeduplicate(t *testing.T) {
	t.Parallel()

	runner := makeWorker(t)
	runner.scanCompleted()
	runner.deduplicate(t.Context())

	if runner.dedupeDue || runner.status.Dedupe != nil {
		t.Fatal("a Git repository deduplicated its sources")
	}
}
