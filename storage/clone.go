//go:build linux || darwin

package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/flanksource/commons-db/sqlite"
	"github.com/google/uuid"
	"golang.org/x/sys/unix"
)

const cloneOperation = "uir.clone.v1"

// Clone owns a private copy. Close all database connections before calling Close.
type Clone struct {
	Path     string
	Strategy string
	lease    *os.File
}

func (c *Clone) Close() error {
	if c.lease == nil {
		return nil
	}
	err := releaseClone(c.lease)
	c.lease = nil
	return err
}

func releaseClone(lease *os.File) error {
	err := unix.Flock(int(lease.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		err = os.RemoveAll(lease.Name())
	} else if errors.Is(err, syscall.EWOULDBLOCK) {
		err = nil
	}
	return errors.Join(err, lease.Close())
}

func lockClone(dir string, mode int) (*os.File, error) {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(fd, mode|unix.LOCK_NB); err != nil {
		return nil, errors.Join(err, unix.Close(fd))
	}
	return os.NewFile(uintptr(fd), dir), nil
}

// Both the client and handler hold a shared directory lock. This also covers
// cancellation while a remote owner is still writing the clone.
func reserveClone(root string) (*Clone, error) {
	dir := filepath.Join(root, uuid.NewString())
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, err
	}
	lease, err := lockClone(dir, unix.LOCK_SH)
	if err != nil {
		return nil, errors.Join(err, os.RemoveAll(dir))
	}
	return &Clone{Path: filepath.Join(dir, "uir.db"), lease: lease}, nil
}

func reapClones(root string) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !validCloneID(entry.Name()) {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		lease, err := lockClone(dir, unix.LOCK_EX)
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if err := errors.Join(os.RemoveAll(dir), lease.Close()); err != nil {
			return err
		}
	}
	return nil
}

func validCloneID(id string) bool {
	value, err := uuid.Parse(id)
	return err == nil && id == value.String()
}

func cloneHandler(source, root string) func(context.Context, *sql.DB, []byte) ([]byte, error) {
	return func(ctx context.Context, pool *sql.DB, payload []byte) (result []byte, err error) {
		if !validCloneID(string(payload)) {
			return nil, errors.New("invalid SQLite clone id")
		}
		dir := filepath.Join(root, string(payload))
		lease, err := lockClone(dir, unix.LOCK_SH)
		if err != nil {
			return nil, err
		}
		defer func() { err = errors.Join(err, releaseClone(lease)) }()
		dest := filepath.Join(dir, "uir.db")
		if _, err := os.Lstat(dest); !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("clone destination must be absent: %s", dest)
		}
		strategy, err := copyDatabase(ctx, pool, source, dest, reflinkDatabase)
		if err != nil {
			return nil, err
		}
		return []byte(strategy), nil
	}
}

func copyDatabase(ctx context.Context, pool *sql.DB, source, dest string, reflink func(string, string) (string, error)) (string, error) {
	strategy, err := checkpointAndClone(ctx, pool, source, dest, reflink)
	if err == nil {
		return strategy, nil
	}
	if !errors.Is(err, syscall.ENOTSUP) && !errors.Is(err, syscall.EXDEV) && !errors.Is(err, syscall.ENOTTY) {
		return "", fmt.Errorf("clone SQLite database: %w", err)
	}
	if err := os.Remove(dest); err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if _, err := pool.ExecContext(ctx, "VACUUM INTO ?", dest); err != nil {
		return "", fmt.Errorf("vacuum SQLite clone: %w", err)
	}
	return "vacuum-into", nil
}

// The managed writer serializes Git publications. Environment publications
// can use another connection, so hold SQLite's writer lock during the copy.
func checkpointAndClone(ctx context.Context, pool *sql.DB, source, dest string, reflink func(string, string) (string, error)) (strategy string, err error) {
	conn, err := pool.Conn(ctx)
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	var before, after int64
	if err := conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&before); err != nil {
		return "", err
	}
	var busy, frames, completed int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &completed); err != nil {
		return "", err
	}
	if busy != 0 || frames != completed {
		return "", fmt.Errorf("cannot clone SQLite database: checkpoint busy=%d, completed %d of %d frames", busy, completed, frames)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return "", err
	}
	defer func() {
		_, rollbackErr := conn.ExecContext(context.WithoutCancel(ctx), "ROLLBACK")
		err = errors.Join(err, rollbackErr)
	}()
	if err := conn.QueryRowContext(ctx, "PRAGMA data_version").Scan(&after); err != nil {
		return "", err
	}
	if before != after {
		return "", errors.New("SQLite catalog changed during checkpoint")
	}
	return reflink(source, dest)
}

func validateClone(ctx context.Context, path string) (err error) {
	pool, err := sql.Open("sqlite", sqlite.ReadOnlyDSN(path))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, pool.Close()) }()
	var check string
	if err := pool.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil {
		return err
	}
	if strings.TrimSpace(check) != "ok" {
		return fmt.Errorf("SQLite clone integrity: %s", check)
	}
	return nil
}
