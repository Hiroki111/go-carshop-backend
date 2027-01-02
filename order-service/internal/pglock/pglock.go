package pglock

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Lock is a Postgres session-level advisory lock. It lives as long as the
// database connection that took it, so while the lock is held, the Lock keeps
// one connection of the pool for itself.
//
// A Lock is not safe for concurrent use: TryAcquire and Release must be called
// from one goroutine at a time, because they change its fields without any
// locking. The outbox relay does that by calling both from Run.
type Lock struct {
	db   *sql.DB
	conn *sql.Conn
	key  int64
}

func New(db *sql.DB, key int64) *Lock {
	return &Lock{db: db, key: key}
}

func (l *Lock) TryAcquire(ctx context.Context) (bool, error) {
	if l.conn != nil {
		if err := l.conn.PingContext(ctx); err != nil {
			_ = l.resetConn()
			return false, fmt.Errorf("the session to the DB is gone: %w", err)
		}
		return true, nil
	}

	conn, err := l.db.Conn(ctx)
	if err != nil {
		return false, fmt.Errorf("acquire DB conn failed: %w", err)
	}
	l.conn = conn

	hasLock := false
	if err := l.conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, l.key).Scan(&hasLock); err != nil {
		_ = l.resetConn()
		return false, fmt.Errorf("pg_try_advisory_lock: %w", err)
	}

	if !hasLock {
		_ = l.resetConn()
	}

	return hasLock, nil
}

func (l *Lock) Release(ctx context.Context) error {
	if l.conn == nil {
		return nil
	}

	unlocked := false
	err := l.conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, l.key).Scan(&unlocked)
	resetConnErr := l.resetConn()

	if err != nil {
		return errors.Join(fmt.Errorf("pg_advisory_unlock: %w", err), resetConnErr)
	}
	if !unlocked {
		return errors.Join(errors.New("advisory lock was not held by this session"), resetConnErr)
	}

	return resetConnErr
}

func (l *Lock) resetConn() error {
	if l.conn == nil {
		return nil
	}
	err := l.conn.Close()
	l.conn = nil
	return err
}
