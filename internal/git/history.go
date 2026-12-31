package git

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/inode64/fsledger/internal/fault"
)

// HistoryQuery selects commits, the newest first. A zero Before and an empty Path select all of them.
type HistoryQuery struct {
	Before time.Time
	Path   string
	// Commits is the most commits returned, and Paths the most changed paths listed in each.
	Commits, Paths int
}

// Revision is a commit without the contents it recorded.
type Revision struct {
	Time    time.Time `json:"time"`
	Commit  string    `json:"commit"`
	Summary string    `json:"summary"`
	// Changes may list only some of the Changed paths.
	Changes []Change `json:"changes"`
	Changed int      `json:"changed"`
}

// Change is a source path and Git's letter for what happened to it: A, M, D or T.
type Change struct {
	Path   string `json:"path"`
	Status string `json:"status"`
}

// History returns the commits of HEAD that a query selects.
func (r *Repository) History(ctx context.Context, query HistoryQuery) ([]Revision, error) {
	args := []string{
		"log", "-z", "--no-renames", "--name-status", "--format=" + revisionMark + commitFormat + " %s",
		"--max-count=" + strconv.Itoa(query.Commits),
	}

	if !query.Before.IsZero() {
		option, err := beforeOption(query.Before)
		if err != nil {
			return nil, err
		}

		args = append(args, option)
	}

	args = append(args, "HEAD", "--")
	if query.Path != "" {
		args = append(args, query.Path)
	}

	output := revisionWriter{limit: query.Paths, revisions: []Revision{}, status: "", pending: nil}

	err := r.execute(ctx, "", &output, args)

	return output.revisions, err
}

const (
	// Restore and history both select by committer time, which can differ from author time.
	commitFormat = "%H %ct"
	// revisionMark tells the line of a commit from the one-letter status that precedes each path.
	revisionMark   = "commit "
	revisionFields = 3
)

func parseCommitTime(stamp string) (time.Time, error) {
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return time.Time{}, fault.Wrap("parse commit date", err)
	}

	return time.Unix(seconds, 0), nil
}

// revisionWriter parses the log while Git writes it: an initial commit can name every file of a tree.
type revisionWriter struct {
	revisions []Revision
	status    string
	pending   []byte
	limit     int
}

func (w *revisionWriter) Write(data []byte) (int, error) {
	size := len(data)

	for len(data) > 0 {
		token, rest, complete := bytes.Cut(data, []byte{0})
		if !complete {
			w.pending = append(w.pending, data...)

			break
		}

		// Only tokens split across writes need a buffer.
		if len(w.pending) > 0 {
			token = append(w.pending, token...)
			w.pending = token[:0]
		}

		err := w.accept(token)
		if err != nil {
			return 0, err
		}

		data = rest
	}

	return size, nil
}

func (w *revisionWriter) accept(token []byte) error {
	if w.status != "" {
		current := &w.revisions[len(w.revisions)-1]
		if current.Changed < w.limit {
			current.Changes = append(current.Changes, Change{Path: "/" + string(token), Status: w.status})
		}

		current.Changed++
		w.status = ""

		return nil
	}

	text := string(token)

	line, found := strings.CutPrefix(text, revisionMark)
	if !found {
		w.status = strings.TrimPrefix(text, "\n")
		if w.status == "" || len(w.revisions) == 0 {
			return fault.New("unexpected Git log output")
		}

		return nil
	}

	fields := strings.SplitN(line, " ", revisionFields)
	if len(fields) != revisionFields {
		return fault.New("unexpected Git log output")
	}

	committed, err := parseCommitTime(fields[1])
	if err != nil {
		return err
	}

	w.revisions = append(w.revisions, Revision{
		Time: committed.UTC(), Commit: fields[0], Summary: fields[2], Changes: []Change{}, Changed: 0,
	})

	return nil
}
