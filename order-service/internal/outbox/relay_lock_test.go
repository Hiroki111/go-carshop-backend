package outbox_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/order-service/internal/domain"
	"github.com/Hiroki111/go-carshop-backend/order-service/internal/outbox"
	"github.com/Hiroki111/go-carshop-backend/order-service/internal/repository"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

var errLockUnavailable = errors.New("lock unavailable")

// lockGroup stands for the one lock that all instances compete for. At most
// one fakeLock of the group holds it at a time.
type lockGroup struct {
	mu     sync.Mutex
	holder *fakeLock
}

// fakeLock is one instance's view of the shared lock. It implements
// outbox.Lock.
type fakeLock struct {
	group *lockGroup

	// Everything below is guarded by group.mu.
	err               error // returned by every TryAcquire while set
	blocked           bool  // this instance can no longer get the lock
	tries             int
	releases          int
	lastReleaseCtxErr error
}

func (g *lockGroup) newLock() *fakeLock {
	return &fakeLock{group: g}
}

func (l *fakeLock) TryAcquire(ctx context.Context) (bool, error) {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()

	l.tries++
	if l.err != nil {
		return false, l.err
	}
	if l.blocked {
		if l.group.holder == l {
			l.group.holder = nil
		}
		return false, nil
	}
	if l.group.holder == nil || l.group.holder == l {
		l.group.holder = l
		return true, nil
	}
	return false, nil
}

func (l *fakeLock) Release(ctx context.Context) error {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()

	l.releases++
	l.lastReleaseCtxErr = ctx.Err()
	if l.group.holder == l {
		l.group.holder = nil
	}
	return nil
}

// Lose makes this instance lose the lock, the way a dropped database
// connection does, and keeps it from getting the lock back.
func (l *fakeLock) Lose() {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()

	l.blocked = true
	if l.group.holder == l {
		l.group.holder = nil
	}
}

func (l *fakeLock) SetError(err error) {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()
	l.err = err
}

func (l *fakeLock) Tries() int {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()
	return l.tries
}

func (l *fakeLock) Releases() int {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()
	return l.releases
}

// ReleaseCtxErr is the state of the context that the last Release got.
func (l *fakeLock) ReleaseCtxErr() error {
	l.group.mu.Lock()
	defer l.group.mu.Unlock()
	return l.lastReleaseCtxErr
}

// setupShared returns a repository over an empty in-memory database. Several
// relays, standing for several instances, can be built over it.
func setupShared(t *testing.T) (*repository.Repository, *gorm.DB) {
	t.Helper()

	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{
		TranslateError: true,
		Logger:         logger.Default.LogMode(logger.Silent),
	})
	require.NoError(t, err)

	sqlDB, err := db.DB()
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	repo := repository.NewRepository(db)
	require.NoError(t, repo.Migrate())

	return repo, db
}

// newLockedRelay builds one instance: a relay that needs the lock, and the
// publisher that records what this instance sent.
func newLockedRelay(t *testing.T, repo *repository.Repository, lock outbox.Lock) (*outbox.Relay, *fakePublisher) {
	t.Helper()

	publisher := &fakePublisher{}
	relay := outbox.NewRelay(repo, publisher, outbox.Config{
		BatchSize:    5,
		PollInterval: 10 * time.Millisecond,
		Lock:         lock,
	})
	return relay, publisher
}

// seedRange records events number from..to, inclusive, so that a test can
// record more events later without repeating an event ID.
func seedRange(t *testing.T, db *gorm.DB, from, to int) []domain.OutboxEvent {
	t.Helper()

	events := make([]domain.OutboxEvent, 0, to-from+1)
	for n := from; n <= to; n++ {
		events = append(events, newEvent(uint(n%2)+1, n))
	}
	return seedEvents(t, db, events...)
}

func TestRun_WithTheLockItPublishesTheWaitingEventsInOrder(t *testing.T) {
	repo, db := setupShared(t)
	group := &lockGroup{}
	lock := group.newLock()
	relay, publisher := newLockedRelay(t, repo, lock)
	events := seedRange(t, db, 1, 12)
	stop := runInBackground(t, relay)

	require.Eventually(t, func() bool {
		return len(publisher.Delivered()) == len(events)
	}, 2*time.Second, 5*time.Millisecond)
	require.Equal(t, messagesOf(events), publisher.Delivered())
	require.Equal(t, idsOf(events), publishedIDs(t, db))

	stop()
}

func TestRun_WithoutTheLockItPublishesNothingButKeepsTrying(t *testing.T) {
	repo, db := setupShared(t)
	group := &lockGroup{}
	otherInstance := group.newLock()
	acquired, err := otherInstance.TryAcquire(context.Background())
	require.NoError(t, err)
	require.True(t, acquired)

	lock := group.newLock()
	relay, publisher := newLockedRelay(t, repo, lock)
	seedRange(t, db, 1, 3)
	stop := runInBackground(t, relay)

	require.Eventually(t, func() bool {
		return lock.Tries() >= 5
	}, 2*time.Second, 5*time.Millisecond, "a waiting instance asks for the lock on every round")
	require.Empty(t, publisher.Attempts())
	require.Empty(t, publishedIDs(t, db))

	stop()
}

// Without the lock, both relays would find the same waiting events and both
// would send them.
func TestRun_TwoInstancesOverOneDatabasePublishEachEventOnce(t *testing.T) {
	repo, db := setupShared(t)
	group := &lockGroup{}
	lockA, lockB := group.newLock(), group.newLock()
	relayA, publisherA := newLockedRelay(t, repo, lockA)
	relayB, publisherB := newLockedRelay(t, repo, lockB)
	events := seedRange(t, db, 1, 20)
	stopA := runInBackground(t, relayA)
	stopB := runInBackground(t, relayB)

	require.Eventually(t, func() bool {
		return len(publisherA.Delivered())+len(publisherB.Delivered()) >= len(events)
	}, 2*time.Second, 5*time.Millisecond)
	// Give a second sender every chance to show up.
	time.Sleep(100 * time.Millisecond)

	sender, bystander := publisherA, publisherB
	if len(sender.Attempts()) == 0 {
		sender, bystander = publisherB, publisherA
	}
	require.Equal(t, messagesOf(events), sender.Delivered(), "one instance sends every event once, in order")
	require.Empty(t, bystander.Attempts(), "the other instance sends nothing")
	require.Equal(t, idsOf(events), publishedIDs(t, db))

	stopA()
	stopB()
}

func TestRun_WhenTheHolderStopsItReleasesTheLockAndAnotherInstanceTakesOver(t *testing.T) {
	repo, db := setupShared(t)
	group := &lockGroup{}
	lockA, lockB := group.newLock(), group.newLock()
	relayA, publisherA := newLockedRelay(t, repo, lockA)
	relayB, publisherB := newLockedRelay(t, repo, lockB)
	first := seedRange(t, db, 1, 3)
	stopA := runInBackground(t, relayA)
	require.Eventually(t, func() bool {
		return len(publisherA.Delivered()) == len(first)
	}, 2*time.Second, 5*time.Millisecond)

	stopB := runInBackground(t, relayB)
	require.Eventually(t, func() bool {
		return lockB.Tries() >= 3
	}, 2*time.Second, 5*time.Millisecond, "B is waiting for the lock")

	stopA()
	require.Equal(t, 1, lockA.Releases(), "the holder gives the lock up when it stops")
	// The context of Run is already cancelled at that point. A release that
	// reused it would fail against a real database.
	require.NoError(t, lockA.ReleaseCtxErr(), "the lock must be released with a context that is still alive")

	second := seedRange(t, db, 4, 6)
	require.Eventually(t, func() bool {
		return len(publisherB.Delivered()) == len(second)
	}, 2*time.Second, 5*time.Millisecond)
	require.Equal(t, messagesOf(second), publisherB.Delivered(), "B sends only what A had not sent")
	require.Equal(t, messagesOf(first), publisherA.Delivered())
	require.Equal(t, idsOf(append(first, second...)), publishedIDs(t, db))

	stopB()
}

// A holder can lose the lock without being told, for example when its database
// connection drops. It finds out the next time it asks for the lock, and must
// stop sending from then on.
func TestRun_AfterLosingTheLockItStopsPublishingAndAnotherInstanceContinues(t *testing.T) {
	repo, db := setupShared(t)
	group := &lockGroup{}
	lockA, lockB := group.newLock(), group.newLock()
	relayA, publisherA := newLockedRelay(t, repo, lockA)
	relayB, publisherB := newLockedRelay(t, repo, lockB)
	first := seedRange(t, db, 1, 2)
	stopA := runInBackground(t, relayA)
	require.Eventually(t, func() bool {
		return len(publisherA.Delivered()) == len(first)
	}, 2*time.Second, 5*time.Millisecond)

	lockA.Lose()
	triesAtLoss := lockA.Tries()
	second := seedRange(t, db, 3, 4)
	require.Eventually(t, func() bool {
		return lockA.Tries() >= triesAtLoss+3
	}, 2*time.Second, 5*time.Millisecond)
	require.Equal(t, messagesOf(first), publisherA.Attempts(), "A sends nothing after it lost the lock")
	require.Empty(t, publishedIDs(t, db)[len(first):])

	stopB := runInBackground(t, relayB)
	require.Eventually(t, func() bool {
		return len(publisherB.Delivered()) == len(second)
	}, 2*time.Second, 5*time.Millisecond)
	require.Equal(t, messagesOf(second), publisherB.Delivered())
	require.Equal(t, messagesOf(first), publisherA.Attempts())

	stopA()
	stopB()
}

// If the lock can't be checked, the relay doesn't know that it is the only
// sender, so it waits. It mustn't give up, though.
func TestRun_ALockErrorCountsAsNotHeldAndTheRelayTriesAgain(t *testing.T) {
	repo, db := setupShared(t)
	group := &lockGroup{}
	lock := group.newLock()
	lock.SetError(errLockUnavailable)
	relay, publisher := newLockedRelay(t, repo, lock)
	events := seedRange(t, db, 1, 3)
	stop := runInBackground(t, relay)

	require.Eventually(t, func() bool {
		return lock.Tries() >= 5
	}, 2*time.Second, 5*time.Millisecond)
	require.Empty(t, publisher.Attempts())

	lock.SetError(nil)
	require.Eventually(t, func() bool {
		return len(publisher.Delivered()) == len(events)
	}, 2*time.Second, 5*time.Millisecond)
	require.Equal(t, messagesOf(events), publisher.Delivered())

	stop()
}
