package sqlite

import (
	"context"

	"github.com/bigbadbyte/runbox/cli"
	"github.com/bigbadbyte/runbox/control/store"
)

// Linking this package adds `runbox server start -store sqlite:<path>`.
func init() {
	cli.RegisterStore("sqlite", func(ctx context.Context, path string) (store.Store, func() error, error) {
		s, err := Open(ctx, path)
		if err != nil {
			return nil, nil, err
		}
		return s, s.Close, nil
	})
}
