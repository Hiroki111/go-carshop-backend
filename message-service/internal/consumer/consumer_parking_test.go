package consumer_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/processor"
	"github.com/stretchr/testify/require"
)

// A record that fails again and again for a reason that may pass (a service
// that is down) must not hold up the records behind it for ever. After
// Config.MaxAttempts failed attempts the consumer parks it: it publishes it to
// the parking topic, commits it, and goes on. Someone replays it later.

const maxAttempts = 3

func TestRun_ParksARecordAfterItsLastAllowedAttempt(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(failWith(errTransient))
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	stop()

	require.Equal(t, []string{
		"process event-1 (attempt 1)",
		"process event-1 (attempt 2)",
		"process event-1 (attempt 3)",
		"park event-1",
		"commit event-1",
	}, numberAttempts(f.journal.Entries()))
	parked := f.parker.Published()
	require.Len(t, parked, 1)
	require.Equal(t, record("event-1").Key, parked[0].key, "the parked record keeps the original key")
	require.Equal(t, record("event-1").Value, parked[0].value, "the parked record keeps the original value")
	require.Equal(t, []string{"event-1"}, valuesOfRecords(f.source.Committed()))
	require.Empty(t, f.dlq.Published(), "a record that may still succeed is parked, not dead-lettered")
}

func TestRun_DoesNotParkARecordThatSucceedsOnItsLastAllowedAttempt(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(results(errTransient, errTransient))
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	stop()

	require.Equal(t, []string{
		"process event-1", // fails
		"process event-1", // fails
		"process event-1", // succeeds
		"commit event-1",
	}, f.journal.Entries())
	require.Empty(t, f.parker.Published())
	require.Empty(t, f.dlq.Published())
}

// Whoever looks at a parked record has only its headers to go by.
func TestRun_SaysWhyARecordWasParked(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(results(
		errors.New("first failure"),
		errors.New("second failure"),
		errors.New("third failure"),
	))
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	stop()

	parked := f.parker.Published()
	require.Len(t, parked, 1)
	require.Equal(t, "gave up after 3 attempts: third failure", parked[0].reason,
		"the reason gives the number of attempts and the error of the last one")
}

// The point of parking: the partition moves on.
func TestRun_ProcessesTheNextRecordAfterParkingOne(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(func(_ context.Context, value string) error {
		if value == "event-1" {
			return errTransient
		}
		return nil
	})
	f.source.Enqueue(record("event-1"), record("event-2"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-2", 1)
	stop()

	require.Equal(t, []string{
		"process event-1 (attempt 1)",
		"process event-1 (attempt 2)",
		"process event-1 (attempt 3)",
		"park event-1",
		"commit event-1",
		"process event-2 (attempt 1)",
		"commit event-2",
	}, numberAttempts(f.journal.Entries()))
	require.Equal(t, []string{"event-1"}, f.parker.PublishedRecordValues())
}

// The attempts are counted per record: using them up on one record leaves the
// next one with all of its own.
func TestRun_GivesEveryRecordItsOwnAttempts(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(failWith(errTransient))
	f.source.Enqueue(record("event-1"), record("event-2"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-2", 1)
	stop()

	require.Equal(t, []string{
		"process event-1 (attempt 1)",
		"process event-1 (attempt 2)",
		"process event-1 (attempt 3)",
		"park event-1",
		"commit event-1",
		"process event-2 (attempt 1)",
		"process event-2 (attempt 2)",
		"process event-2 (attempt 3)",
		"park event-2",
		"commit event-2",
	}, numberAttempts(f.journal.Entries()))
}

// A record that can never succeed has no use for a second attempt, and
// belongs in the dead-letter topic, where replaying it makes sense only once
// somebody fixed its cause.
func TestRun_DeadLettersAPermanentFailureAtOnceInsteadOfParkingIt(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(failWith(fmt.Errorf("%w: no such user", processor.ErrPermanent)))
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	stop()

	require.Equal(t, []string{"process event-1", "dead-letter event-1", "commit event-1"}, f.journal.Entries())
	require.Empty(t, f.parker.Published())
}

// The consumer waits between the attempts of a record, to give a service that
// is down time to come back. After the last attempt there is nothing to wait
// for.
func TestRun_DoesNotWaitAfterTheLastAttempt(t *testing.T) {
	delays := &backoffLog{}
	f := setupWithConfig(t, consumer.Config{Backoff: delays.Delay, MaxAttempts: maxAttempts})
	f.processor.SetHandler(failWith(errTransient))
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	attempts := delays.Attempts() // before stop: ending the consumer may ask the policy once more
	stop()

	require.Equal(t, []int{0, 1}, attempts, "three attempts have two gaps between them")
}

// The parking topic can be down too. The record must stay where it is, as it
// does for the dead-letter topic: committing it would lose the event.
func TestRun_DoesNotDropARecordWhenTheParkingTopicIsDown(t *testing.T) {
	delays := &backoffLog{}
	f := setupWithConfig(t, consumer.Config{Backoff: delays.Delay, MaxAttempts: maxAttempts})
	f.processor.SetHandler(failWith(errTransient))
	f.parker.FailPublishes(errBroker, errBroker)
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	attempts := delays.Attempts() // before stop: ending the consumer may ask the policy once more
	stop()

	entries := f.journal.Entries()
	require.Equal(t, 3, f.journal.Count("process event-1"), "a failed publish retries the publish, not the processing")
	require.Equal(t, 2, f.journal.Count("park event-1 (failed)"))
	require.Equal(t, 1, f.journal.Count("park event-1"))
	require.Less(t, indexOf(t, entries, "park event-1"), indexOf(t, entries, "commit event-1"),
		"the record is committed only after it was parked")
	require.Equal(t, []string{"event-1"}, valuesOfRecords(f.source.Committed()))
	require.Len(t, attempts, 4, "two waits between the attempts, and one after each failed publish")
}

// Shutting down while the parking topic is still down must not commit the
// record either: it was neither processed nor parked, so the next run has to
// receive it again.
func TestRun_DoesNotCommitARecordThatWasNotParkedBeforeShutdown(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	f.processor.SetHandler(failWith(errTransient))
	f.parker.FailPublishes(slices.Repeat([]error{errBroker}, 1000)...)
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)
	f.waitFor(t, "park event-1 (failed)", 1)

	stop()

	require.Empty(t, f.parker.Published())
	require.Empty(t, f.source.CommitCalls(), "a record that was not parked must not be committed")
}

// If shutdown begins right after the record was parked, it must still be
// committed. Otherwise the next run would go through all the attempts again
// and park it a second time.
func TestRun_CommitsAParkedRecordWhenShutdownBeginsAfterThePublish(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.processor.SetHandler(failWith(errTransient))
	f.parker.SetAfterPublish(cancel)
	f.source.Enqueue(record("event-1"))

	runUntilReturn(t, ctx, f.consumer)

	require.Equal(t, 1, f.journal.Count("park event-1"))
	require.Equal(t, 1, f.journal.Count("commit event-1"))
	calls := f.source.CommitCalls()
	require.Len(t, calls, 1)
	require.NoError(t, calls[0].ctxErr, "the commit must not be cancelled by the shutdown")
	require.True(t, calls[0].hasDeadline, "the commit must be bounded in time")
}

// Shutting down in the middle of the attempts says nothing about the record:
// it is neither parked nor committed, and the next run starts its attempts from
// the beginning.
func TestRun_DoesNotParkARecordWhenCancelledBeforeItsLastAttempt(t *testing.T) {
	f := setupWithMaxAttempts(t, maxAttempts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.processor.SetHandler(func(context.Context, string) error {
		if f.journal.Count("process event-1") == 2 {
			cancel() // shutdown begins during the second attempt
		}
		return errTransient
	})
	f.source.Enqueue(record("event-1"))

	runUntilReturn(t, ctx, f.consumer)

	require.Equal(t, []string{"process event-1", "process event-1"}, f.journal.Entries())
	require.Empty(t, f.parker.Published())
	require.Empty(t, f.source.Committed())
}

// Without a limit the consumer keeps the behaviour it had before parking
// existed: it retries for as long as it takes.
func TestRun_WithoutALimitRetriesUntilTheRecordSucceeds(t *testing.T) {
	f := setupWithMaxAttempts(t, 0)
	f.processor.SetHandler(results(slices.Repeat([]error{errTransient}, 20)...))
	f.source.Enqueue(record("event-1"))
	stop := runInBackground(t, f.consumer)

	f.waitFor(t, "commit event-1", 1)
	stop()

	require.Equal(t, 21, f.journal.Count("process event-1"))
	require.Empty(t, f.parker.Published())
}

// numberAttempts adds "(attempt n)" to the "process" entries of each record, so
// that a test can say which attempt it means without counting.
func numberAttempts(entries []string) []string {
	counts := map[string]int{}
	numbered := make([]string, len(entries))
	for i, entry := range entries {
		numbered[i] = entry
		if value, ok := strings.CutPrefix(entry, "process "); ok {
			counts[value]++
			numbered[i] = fmt.Sprintf("process %s (attempt %d)", value, counts[value])
		}
	}
	return numbered
}
