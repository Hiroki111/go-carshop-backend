//go:build integration

// These tests need a real Postgres. Point ORDER_SERVICE_TEST_DSN at a database
// you can use freely, for example the one in docker-compose:
//
//	ORDER_SERVICE_TEST_DSN="host=localhost port=5433 user=... password=... dbname=... sslmode=disable" \
//	  go test -tags integration ./internal/pglock/ -count=1
//
// They take advisory locks with random keys and don't write any table.
package pglock_test

import (
	"context"
	"database/sql"
	"math/rand"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"github.com/Hiroki111/go-carshop-backend/order-service/internal/pglock"
)

const dsnVariable = "ORDER_SERVICE_TEST_DSN"

// openDB returns a pool, like the one that each instance of the service has.
// The tests give every lock a pool of its own: two instances are two
// processes, and they never share database sessions. A lock that was only
// handed back to a shared pool would look released to its neighbour in the
// same pool, because it would get the same session and Postgres lets a
// session take its own lock again.
func openDB(t *testing.T) *sql.DB {
	t.Helper()

	dsn := os.Getenv(dsnVariable)
	if dsn == "" {
		t.Skipf("%s is not set", dsnVariable)
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)

	sqlDB, err := db.DB()
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	return sqlDB
}

// newKey returns a key that no other test, and no relay that happens to be
// running against the same database, is likely to use.
func newKey() int64 {
	return rand.Int63n(1<<31-1) + 1
}

// instance is what one instance of the service has: its own pool, and a lock
// that takes its connection from that pool.
type instance struct {
	db   *sql.DB
	lock *pglock.Lock
}

func newInstance(t *testing.T, key int64) *instance {
	t.Helper()

	db := openDB(t)
	lock := pglock.New(db, key)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = lock.Release(ctx)
	})
	return &instance{db: db, lock: lock}
}

func testContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func tryAcquire(t *testing.T, in *instance) bool {
	t.Helper()

	held, err := in.lock.TryAcquire(testContext(t))
	require.NoError(t, err)
	return held
}

func release(t *testing.T, in *instance) {
	t.Helper()

	require.NoError(t, in.lock.Release(testContext(t)))
}

// holderPID returns the Postgres backend that holds the advisory lock with
// this key.
func holderPID(t *testing.T, db *sql.DB, key int64) int {
	t.Helper()

	var pid int
	require.NoError(t, db.QueryRowContext(testContext(t),
		`SELECT pid FROM pg_locks WHERE locktype = 'advisory' AND granted AND objid::bigint = $1`,
		key,
	).Scan(&pid))
	return pid
}

func terminateBackend(t *testing.T, db *sql.DB, pid int) {
	t.Helper()

	var terminated bool
	require.NoError(t, db.QueryRowContext(testContext(t), `SELECT pg_terminate_backend($1)`, pid).Scan(&terminated))
	require.True(t, terminated)
}

func TestTryAcquire_OnlyOneLockWithTheSameKeyGetsIt(t *testing.T) {
	key := newKey()
	first, second := newInstance(t, key), newInstance(t, key)

	require.True(t, tryAcquire(t, first))
	require.False(t, tryAcquire(t, second), "the second must not wait for the first: it gets false at once")
	require.False(t, tryAcquire(t, second))
	require.True(t, tryAcquire(t, first), "the holder still holds it")
}

func TestRelease_LetsAnotherLockTakeOver(t *testing.T) {
	key := newKey()
	first, second := newInstance(t, key), newInstance(t, key)
	require.True(t, tryAcquire(t, first))
	require.False(t, tryAcquire(t, second))

	release(t, first)

	require.True(t, tryAcquire(t, second))
	require.False(t, tryAcquire(t, first), "the lock now belongs to the second one")
}

// The lock is tied to a database connection. Holding it takes one connection
// out of the pool, and releasing it must give the connection back. A waiting
// instance holds none.
func TestTryAcquire_UsesOneConnectionOnlyWhileTheLockIsHeld(t *testing.T) {
	key := newKey()
	first, second := newInstance(t, key), newInstance(t, key)
	require.Zero(t, first.db.Stats().InUse)

	require.True(t, tryAcquire(t, first))
	require.Equal(t, 1, first.db.Stats().InUse, "the holder keeps one connection")

	require.False(t, tryAcquire(t, second))
	require.Zero(t, second.db.Stats().InUse, "a lock that did not get it keeps no connection")

	release(t, first)
	require.Zero(t, first.db.Stats().InUse, "releasing gives the connection back")
}

func TestTryAcquire_AskingAgainWhileHoldingDoesNotStackTheLock(t *testing.T) {
	key := newKey()
	first, second := newInstance(t, key), newInstance(t, key)

	require.True(t, tryAcquire(t, first))
	require.True(t, tryAcquire(t, first))
	require.True(t, tryAcquire(t, first))
	release(t, first)

	require.True(t, tryAcquire(t, second), "one release is enough, however many times the holder asked")
}

func TestRelease_WhenTheLockIsNotHeldDoesNothing(t *testing.T) {
	key := newKey()
	holder, bystander, newcomer := newInstance(t, key), newInstance(t, key), newInstance(t, key)
	require.True(t, tryAcquire(t, holder))

	release(t, bystander)
	release(t, bystander)

	require.False(t, tryAcquire(t, newcomer), "a lock that never held it can't release the holder's")
	require.True(t, tryAcquire(t, holder))
}

func TestTryAcquire_LocksWithDifferentKeysDoNotAffectEachOther(t *testing.T) {
	first, second := newInstance(t, newKey()), newInstance(t, newKey())

	require.True(t, tryAcquire(t, first))
	require.True(t, tryAcquire(t, second))

	release(t, first)
	require.True(t, tryAcquire(t, second), "the second one is untouched")
}

// When the holder's connection dies (a crash, a network failure, a restart of
// Postgres) Postgres frees the lock by itself, and another instance can take
// over. The old holder must find out that it no longer holds the lock.
func TestTryAcquire_WhenTheHoldersConnectionDiesAnotherLockTakesOverAndTheHolderKnows(t *testing.T) {
	key := newKey()
	first, second := newInstance(t, key), newInstance(t, key)
	require.True(t, tryAcquire(t, first))

	terminateBackend(t, first.db, holderPID(t, first.db, key))

	require.Eventually(t, func() bool {
		held, _ := second.lock.TryAcquire(testContext(t))
		return held
	}, 5*time.Second, 50*time.Millisecond, "the second one takes over once Postgres has dropped the dead session")

	// The error, if any, doesn't matter here. The answer must be "not held".
	held, _ := first.lock.TryAcquire(testContext(t))
	require.False(t, held, "the first one must not believe that it still holds the lock")
}

func TestTryAcquire_AfterItsConnectionDiedTheHolderCanGetTheLockAgain(t *testing.T) {
	key := newKey()
	in := newInstance(t, key)
	require.True(t, tryAcquire(t, in))
	oldPID := holderPID(t, in.db, key)

	terminateBackend(t, in.db, oldPID)

	require.Eventually(t, func() bool {
		held, _ := in.lock.TryAcquire(testContext(t))
		return held
	}, 5*time.Second, 50*time.Millisecond, "nobody else wants the lock, so it gets it back on a new connection")
	require.NotEqual(t, oldPID, holderPID(t, in.db, key))
}
