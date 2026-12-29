package git

import (
	"slices"
	"testing"
)

// Git can split any header or path across writes, and the caller can reuse each buffer immediately.
func TestHistoryAcrossWrites(t *testing.T) {
	t.Parallel()

	const output = "commit abc 1000 initial\x00\nA\x00etc/año\x00A\x00etc/b\x00"

	for size := 1; size <= len(output); size++ {
		writer := revisionWriter{limit: 1, revisions: nil, status: "", pending: nil}

		for chunk := range slices.Chunk([]byte(output), size) {
			n, err := writer.Write(chunk)
			if err != nil || n != len(chunk) {
				t.Fatalf("chunk size %d: wrote %d bytes: %v", size, n, err)
			}

			clear(chunk)
		}

		want := []Change{{Path: "/etc/año", Status: "A"}}
		if len(writer.revisions) != 1 || writer.revisions[0].Summary != "initial" ||
			writer.revisions[0].Changed != 2 || !slices.Equal(writer.revisions[0].Changes, want) {
			t.Fatalf("chunk size %d: got %+v", size, writer.revisions)
		}
	}
}
