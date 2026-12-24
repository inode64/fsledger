package mirror

import (
	"context"
	"fmt"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
)

// copyStable copies path and fails with a missing name only once the source is gone. The name may also be back
// already, or the missing one belong to the mirror: taken for a deletion, it would prune the copy of a file that
// exists.
func (s *Sync) copyStable(ctx context.Context, path, relative string, mode copyMode) error {
	return integrity.RetryUnstable(path, func() error {
		err := ctx.Err()
		if err != nil {
			return fault.Wrap("copy cancelled", err)
		}

		err = s.copy(ctx, path, relative, mode)
		if !integrity.Missing(err) {
			return err
		}

		_, sourceErr := sourceDirectory(path)
		if integrity.Missing(sourceErr) {
			return err
		}

		return fmt.Errorf("%w: name missing during the copy: %w", integrity.ErrUnstable, err)
	})
}
