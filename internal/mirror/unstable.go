package mirror

import (
	"context"

	"github.com/inode64/fsledger/internal/fault"
	"github.com/inode64/fsledger/internal/integrity"
)

func (s *Sync) copyStable(ctx context.Context, path, relative string, mode copyMode) error {
	return integrity.RetryUnstable(path, func() error {
		err := ctx.Err()
		if err != nil {
			return fault.Wrap("copy cancelled", err)
		}

		return s.copy(ctx, path, relative, mode)
	})
}
