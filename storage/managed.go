//go:build linux || darwin

package storage

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"

	commonsdb "github.com/flanksource/commons-db/db"
	"github.com/flanksource/commons-db/sqlite"
	"gorm.io/gorm"
)

// ManagedHandler checks its publication identity and applies changes in one
// writer transaction. It must not perform Git reads or re-enter the owner.
type ManagedHandler func(context.Context, *gorm.DB, []byte) ([]byte, error)

// ManagedGuard can skip an operation while a lease is unavailable. A successful
// acquisition stays held through the handler's transaction commit.
type ManagedGuard func(context.Context) (release func() error, acquired bool, err error)

type ManagedOptions struct {
	Path, Version, SpoolDir  string
	MaxBytes, SpoolThreshold int64
	Handlers                 map[string]ManagedHandler
	Guards                   map[string]ManagedGuard
}

type Managed struct {
	owner  *sqlite.Managed
	reader *gorm.DB
	root   string
	path   string
}

func OpenManaged(ctx context.Context, options ManagedOptions) (*Managed, error) {
	if !filepath.IsAbs(options.Path) || options.Version == "" {
		return nil, errors.New("managed UIR requires an absolute SQLite path and producer version")
	}
	fingerprint, err := MigrationsFingerprint()
	if err != nil {
		return nil, err
	}
	root := filepath.Join(filepath.Dir(options.Path), "clones", filepath.Base(options.Path))
	handlers := map[string]sqlite.Handler{cloneOperation: cloneHandler(options.Path, root)}
	for name, handler := range options.Handlers {
		if name == cloneOperation || handler == nil {
			return nil, errors.New("invalid managed UIR handler")
		}
		handlers[name] = writerHandler(handler, options.Guards[name])
	}
	owner, err := sqlite.OpenManaged(ctx, sqlite.ManagedOptions{
		Path: options.Path, Version: "uir.v1." + fingerprint + "." + options.Version,
		SpoolDir: options.SpoolDir, MaxBytes: options.MaxBytes, SpoolThreshold: options.SpoolThreshold,
		Handlers: handlers, Init: func(ctx context.Context, pool *sql.DB) error {
			if err := reapClones(root); err != nil {
				return err
			}
			db, err := commonsdb.NewSQLiteGorm(pool)
			if err != nil {
				return err
			}
			if err := db.WithContext(ctx).Exec("PRAGMA foreign_keys = ON").Error; err != nil {
				return err
			}
			return initializeManaged(ctx, db, options.Path, fingerprint)
		},
	})
	if err != nil {
		return nil, err
	}
	reader, err := commonsdb.NewSQLiteGorm(owner.Reader())
	if err != nil {
		return nil, errors.Join(err, owner.Close())
	}
	return &Managed{owner: owner, reader: reader, root: root, path: options.Path}, nil
}

func writerHandler(handler ManagedHandler, guard ManagedGuard) sqlite.Handler {
	return func(ctx context.Context, pool *sql.DB, payload []byte) (_ []byte, err error) {
		if guard != nil {
			release, acquired, guardErr := guard(ctx)
			if guardErr != nil || !acquired {
				return nil, guardErr
			}
			defer func() { err = errors.Join(err, release()) }()
		}
		database, err := commonsdb.NewSQLiteGorm(pool)
		if err != nil {
			return nil, err
		}
		var response []byte
		err = database.WithContext(ctx).Connection(func(conn *gorm.DB) error {
			if err := conn.Exec("PRAGMA foreign_keys = ON").Error; err != nil {
				return err
			}
			return conn.Transaction(func(tx *gorm.DB) error {
				var err error
				response, err = handler(ctx, tx, payload)
				return err
			})
		})
		if err != nil {
			return nil, err
		}
		return response, nil
	}
}

func (m *Managed) Reader() *gorm.DB { return m.reader }
func (m *Managed) Path() string     { return m.path }
func (m *Managed) Close() error     { return m.owner.Close() }
func (m *Managed) Call(ctx context.Context, operation string, payload []byte) ([]byte, error) {
	if operation == cloneOperation {
		return nil, errors.New("use Managed.Clone for clone operations")
	}
	return m.owner.Call(ctx, operation, payload)
}

func (m *Managed) Clone(ctx context.Context) (*Clone, error) {
	clone, err := reserveClone(m.root)
	if err != nil {
		return nil, err
	}
	strategy, err := m.owner.Call(ctx, cloneOperation, []byte(filepath.Base(clone.lease.Name())))
	if err == nil {
		err = validateClone(ctx, clone.Path)
	}
	if err != nil {
		return nil, errors.Join(err, clone.Close())
	}
	clone.Strategy = string(strategy)
	return clone, nil
}
