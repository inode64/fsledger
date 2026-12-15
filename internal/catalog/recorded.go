package catalog

import (
	"context"

	"github.com/inode64/fsledger/internal/integrity"
	"github.com/inode64/fsledger/internal/pathutil"
)

// Records visits the current inventory in path order from one point-in-time view. It takes no store lock,
// so it may run beside inventory operations; the view pins catalog files until it ends, so visit should
// collect what it needs and act on it afterwards.
func (store *Store) Records(ctx context.Context, visit func(integrity.Record) error) error {
	return store.iterate(ctx, currentPrefix, func(path, value []byte) error {
		record, err := unpack(value, path)
		if err != nil {
			return err
		}

		return visit(record)
	})
}

// RecordedOutside returns the topmost inventory paths outside roots, in path order. After a restart
// they are the only record of sources that an incomplete selection could not read.
func (store *Store) RecordedOutside(ctx context.Context, roots []string) ([]string, error) {
	var outside []string

	tops := make(map[string]struct{})

	// Keys are ordered, so an ancestor is always visited before its descendants.
	err := store.iterate(ctx, currentPrefix, func(path, _ []byte) error {
		if pathutil.Within(roots, string(path)) || pathutil.HasAncestor(tops, string(path)) {
			return nil
		}

		name := string(path)
		tops[name] = struct{}{}
		outside = append(outside, name)

		return nil
	})
	if err != nil {
		return nil, err
	}

	return outside, nil
}
