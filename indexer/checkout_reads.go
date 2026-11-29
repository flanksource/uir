package indexer

import (
	"context"
	"errors"
	"sync"

	"github.com/flanksource/commons-db/git"
)

// checkoutRead is one directory's checkout as a run first read it.
type checkoutRead struct {
	once     sync.Once
	checkout git.Checkout
	err      error
}

// readCheckout reads the checkout holding directory once per run: discovery, local dependencies,
// input verification and the checkpoint all see the status the first read saw. Outside a run it
// reads the checkout each time.
func readCheckout(ctx context.Context, directory string) (git.Checkout, error) {
	memo, found := ctx.Value(runMemoKey{}).(*runMemo)
	if !found {
		return git.ReadCheckout(ctx, directory)
	}
	memo.mu.Lock()
	read, exists := memo.checkouts[directory]
	if !exists {
		read = &checkoutRead{}
		memo.checkouts[directory] = read
	}
	memo.mu.Unlock()
	read.once.Do(func() { read.checkout, read.err = git.ReadCheckout(ctx, directory) })
	return read.checkout, read.err
}

// readVisible is the paths Git shows beneath directory; outside a checkout every path is visible.
func readVisible(ctx context.Context, directory string) (git.VisiblePaths, error) {
	checkout, err := readCheckout(ctx, directory)
	if errors.Is(err, git.ErrNotRepository) {
		return git.VisiblePaths{}, nil
	}
	return checkout.Visible, err
}
