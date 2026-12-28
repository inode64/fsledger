package git

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/inode64/fsledger/internal/fault"
)

// WithBlobs scopes a single lazy cat-file process to a synchronous read batch.
// Work must use the supplied repository only for the duration of this call.
func (r *Repository) WithBlobs(work func(*Repository) error) (err error) {
	repo := *r

	var batch blobSession

	repo.blobs = &batch
	defer func() { err = errors.Join(err, batch.finish(repo.bulkTimeout())) }()

	return work(&repo)
}

type blobSession struct {
	process process
	input   io.WriteCloser
	output  *bufio.Reader
	failed  error
}

func (b *blobSession) start(child process) error {
	input, err := child.cmd.StdinPipe()
	if err != nil {
		child.cancel()

		return fault.Wrap("open Git batch input", err)
	}

	output, err := child.cmd.StdoutPipe()
	if err != nil {
		child.cancel()

		return fault.Wrap("open Git batch output", errors.Join(err, input.Close()))
	}

	err = child.start()
	if err != nil {
		return err
	}

	b.process = child
	b.input = input
	b.output = bufio.NewReader(output)

	return nil
}

func (b *blobSession) finish(limit time.Duration) error {
	if b.input == nil {
		return b.failed
	}

	err := b.input.Close()
	if b.failed != nil || err != nil {
		// A broken frame may have unread payload. Do not wait for Git to finish writing it.
		b.process.cancel()
	}

	// Only reads are bounded until here: a Git that does not exit must not hold the caller either.
	defer time.AfterFunc(limit, b.process.cancel).Stop()

	return errors.Join(err, b.process.wait())
}

// Oversize is a valid response. Skipping contents keeps the next request aligned.
func (r *Repository) boundedBlob(ctx context.Context, identifier string, limit int64) ([]byte, bool, error) {
	if !objectID(identifier) {
		return nil, false, fault.New("blob read requires a full object ID")
	}

	if r.blobs == nil {
		var (
			data     []byte
			eligible bool
		)

		err := r.WithBlobs(func(repo *Repository) error {
			var readErr error

			data, eligible, readErr = repo.boundedBlob(ctx, identifier, limit)

			return readErr
		})

		return data, eligible, err
	}

	batch := r.blobs
	if batch.failed != nil {
		return nil, false, batch.failed
	}

	if ctx.Err() != nil {
		return nil, false, fault.Wrap("read Git blob", ctx.Err())
	}

	if batch.input == nil {
		batch.failed = batch.start(r.command(ctx, []string{"cat-file", "--batch-command"}))
		if batch.failed != nil {
			return nil, false, batch.failed
		}
	}

	expiry := time.AfterFunc(r.bulkTimeout(), batch.process.cancel)

	data, eligible, err := readBlob(batch.input, batch.output, identifier, limit)
	if !expiry.Stop() {
		err = errors.Join(err, context.DeadlineExceeded)
	}

	batch.failed = err

	return data, eligible, err
}

func readBlob(input io.Writer, output *bufio.Reader, identifier string, limit int64) ([]byte, bool, error) {
	size, err := blobHeader(input, output, "info", identifier)
	if err != nil || size > limit {
		return nil, false, err
	}

	actual, err := blobHeader(input, output, "contents", identifier)
	if err != nil {
		return nil, false, err
	}

	if actual != size {
		return nil, false, fault.New("Git blob size changed")
	}

	content := make([]byte, size)

	_, err = io.ReadFull(output, content)
	if err != nil {
		return nil, false, fault.Wrap("read Git blob", err)
	}

	terminator, err := output.ReadByte()
	if err != nil {
		return nil, false, fault.Wrap("read Git blob terminator", err)
	}

	if terminator != '\n' {
		return nil, false, fault.New("invalid Git blob terminator")
	}

	return content, true, nil
}

func blobHeader(input io.Writer, output *bufio.Reader, operation, identifier string) (int64, error) {
	_, err := io.WriteString(input, operation+" "+identifier+"\n")
	if err != nil {
		return 0, fault.Wrap("request Git blob", err)
	}

	line, err := output.ReadSlice('\n')
	if err != nil {
		return 0, fault.Wrap("read Git blob header", err)
	}

	text, ok := strings.CutPrefix(string(line[:len(line)-1]), identifier+" blob ")
	if !ok {
		return 0, fault.New("missing or unexpected Git blob")
	}

	size, err := strconv.ParseInt(text, 10, 64)
	if err != nil || size < 0 || strconv.FormatInt(size, 10) != text {
		return 0, fault.New("invalid Git blob size")
	}

	return size, nil
}
