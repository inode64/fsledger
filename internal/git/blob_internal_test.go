package git

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func TestBatchFraming(t *testing.T) {
	t.Parallel()

	identifier := strings.Repeat("a", 40)

	header := identifier + " blob 3\n"
	for _, reply := range []string{
		identifier + " missing\n", identifier + " tree 3\n", "other blob 3\n",
		identifier + " blob -1\n", identifier + " blob 03\n",
		strings.Repeat("a", 5000) + "\n", header, header + identifier + " blob 2\n", header + header + "ab",
		header + header + "abc", header + header + "abc!",
	} {
		_, eligible, err := readBlob(io.Discard, bufio.NewReader(strings.NewReader(reply)), identifier, 3)
		if err == nil || eligible {
			t.Errorf("accepted corrupt reply of %d bytes", len(reply))
		}
	}

	var requests bytes.Buffer

	reader := bufio.NewReader(strings.NewReader(header + header + header + "a\nb\n"))

	_, eligible, err := readBlob(&requests, reader, identifier, 2)
	if err != nil || eligible || requests.String() != "info "+identifier+"\n" {
		t.Fatalf("oversize: %v, %v", eligible, err)
	}

	data, eligible, err := readBlob(&requests, reader, identifier, 3)
	if err != nil || !eligible || string(data) != "a\nb" {
		t.Fatalf("next blob: %q, %v", data, err)
	}

	_, _, err = readBlob(io.Discard, reader, identifier, 3)
	if !errors.Is(err, io.EOF) {
		t.Fatalf("end of stream: %v", err)
	}
}

func batchFixture(t *testing.T) (*Repository, string) {
	t.Helper()

	var repo Repository

	repo.Path = t.TempDir()
	repo.Host = "batch-test"

	_, err := repo.Init(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	err = os.WriteFile(filepath.Join(repo.Path, "data"), []byte("test\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}

	out, err := repo.run(t.Context(), "hash-object", "-w", "data")
	if err != nil {
		t.Fatal(err)
	}

	identifier := strings.TrimSpace(string(out))

	return &repo, identifier
}

func TestBatchUsesOneProcessAndReapsIt(t *testing.T) {
	t.Parallel()

	repo, identifier := batchFixture(t)

	var child process

	err := repo.WithBlobs(func(reader *Repository) error {
		for index := range 64 {
			data, eligible, readErr := reader.boundedBlob(t.Context(), identifier, 5)
			if readErr != nil || !eligible || string(data) != "test\n" {
				t.Fatalf("blob %d: %v", index, readErr)
			}

			if index != 0 && child.cmd != reader.blobs.process.cmd {
				t.Fatal("replaced batch process")
			}

			child = reader.blobs.process
		}

		return nil
	})
	if err != nil || child.cmd == nil || child.cmd.ProcessState == nil || !child.cmd.ProcessState.Success() {
		t.Fatalf("batch failed: %v", err)
	}
}

func TestBatchCancellation(t *testing.T) {
	t.Parallel()
	repo, identifier := batchFixture(t)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	err := repo.WithBlobs(func(reader *Repository) error {
		_, _, readErr := reader.boundedBlob(ctx, identifier, 5)
		if readErr != nil {
			return readErr
		}

		cancel()

		_, _, readErr = reader.boundedBlob(ctx, identifier, 5)

		return readErr
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled batch: %v", err)
	}
}

// The caller sets the pace of a session: an incoming synchronization writes and syncs a source file between reads.
func TestBatchLimitsEachReadAndNotTheWorkBetweenThem(t *testing.T) {
	t.Parallel()

	repo, identifier := batchFixture(t)
	repo.Timeout = time.Second

	err := repo.WithBlobs(func(reader *Repository) error {
		_, _, readErr := reader.boundedBlob(t.Context(), identifier, 5)
		if readErr != nil {
			return readErr
		}

		time.Sleep(repo.Timeout + 100*time.Millisecond)

		_, _, readErr = reader.boundedBlob(t.Context(), identifier, 5)

		return readErr
	})
	if err != nil {
		t.Fatalf("slow caller: %v", err)
	}
}

// A named pipe in place of a loose object leaves Git waiting, as a stalled filesystem would.
func TestBatchStopsAHungRead(t *testing.T) {
	t.Parallel()

	repo, _ := batchFixture(t)
	repo.Timeout = 200 * time.Millisecond
	identifier := strings.Repeat("a", 40)
	directory := filepath.Join(repo.Path, ".git", "objects", identifier[:2])

	err := errors.Join(os.MkdirAll(directory, 0o700), unix.Mkfifo(filepath.Join(directory, identifier[2:]), 0o600))
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = repo.boundedBlob(t.Context(), identifier, 5)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hung read: %v", err)
	}
}

func TestBatchStopsAProcessThatDoesNotExit(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var batch blobSession

	err := batch.start(process{
		expired: ctx.Err,
		release: func() error { return nil },
		cancel:  cancel,
		cmd:     exec.CommandContext(ctx, "sleep", "30"),
	})
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()

	err = batch.finish(100 * time.Millisecond)
	if err == nil || time.Since(started) > 10*time.Second {
		t.Fatalf("finished after %v: %v", time.Since(started), err)
	}
}
