//go:build integration

package kafkasource_test

import (
	"context"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkasource"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkatest"
	"github.com/stretchr/testify/require"
)

// newSource creates a source and closes it when the test ends, failing the test
// if that takes too long: a source that cannot leave its group would otherwise
// hang the whole test run. A test that needs to restart the consumer closes the
// first source itself, which is fine: Close can be called twice.
func newSource(t *testing.T, brokers []string, group, topic string) *kafkasource.Source {
	t.Helper()

	src, err := kafkasource.New(brokers, group, topic)
	require.NoError(t, err)
	t.Cleanup(func() { closeWithin(t, src, kafkatest.Timeout) })
	return src
}

// pollOne waits for the next record. The first call of a new consumer takes a
// moment, because the consumer has to join its group first.
func pollOne(t *testing.T, src *kafkasource.Source) consumer.Record {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	record, err := src.Poll(ctx)
	require.NoError(t, err)
	return record
}

func commit(t *testing.T, src *kafkasource.Source, record consumer.Record) {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
	defer cancel()
	require.NoError(t, src.Commit(ctx, record))
}

func TestSource_HandsOutRecordsInOrderWithTheirDetails(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(
		t, brokers, topic,
		kafkatest.Record("key-1", "value-1"),
		kafkatest.Record("key-2", "value-2"),
		kafkatest.Record("key-3", "value-3"),
	)
	src := newSource(t, brokers, group, topic)

	for i, want := range []string{"1", "2", "3"} {
		record := pollOne(t, src)

		require.Equal(t, []byte("key-"+want), record.Key)
		require.Equal(t, []byte("value-"+want), record.Value)
		require.Equal(t, topic, record.Topic)
		require.Equal(t, int32(0), record.Partition)
		require.Equal(t, int64(i), record.Offset)
	}
}

func TestSource_WaitsForARecordProducedLater(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	src := newSource(t, brokers, group, topic)

	type result struct {
		record consumer.Record
		err    error
	}
	done := make(chan result, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), kafkatest.Timeout)
		defer cancel()
		record, err := src.Poll(ctx)
		done <- result{record: record, err: err}
	}()

	time.Sleep(time.Second) // the consumer is waiting by now: there is nothing to read yet
	select {
	case got := <-done:
		t.Fatalf("Poll returned although the topic is empty: %+v, %v", got.record, got.err)
	default:
	}
	kafkatest.Produce(t, brokers, topic, kafkatest.Record("key-1", "value-1"))

	got := <-done
	require.NoError(t, got.err)
	require.Equal(t, []byte("value-1"), got.record.Value)
}

func TestSource_PollEndsWhenTheCallerGivesUp(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	src := newSource(t, brokers, group, topic)
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	time.AfterFunc(500*time.Millisecond, cancel)
	defer cancel()

	_, err := src.Poll(ctx)

	require.ErrorIs(t, err, context.Canceled)
	require.GreaterOrEqual(t, time.Since(start), 500*time.Millisecond, "Poll waits for a record, it doesn't return at once")
}

// Once a record has been committed, a consumer of the same group that starts
// later continues after it.
func TestSource_ContinuesAfterTheLastCommittedRecord(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(t, brokers, topic, kafkatest.Record("key-1", "value-1"), kafkatest.Record("key-2", "value-2"))
	first := newSource(t, brokers, group, topic)

	commit(t, first, pollOne(t, first))
	closeWithin(t, first, kafkatest.Timeout)
	second := newSource(t, brokers, group, topic)

	record := pollOne(t, second)
	require.Equal(t, []byte("value-2"), record.Value)
	require.Equal(t, int64(1), record.Offset)
}

// A record that was handed out but not committed comes back: this is what makes
// the delivery at-least-once, and what the processor's duplicate check is for.
func TestSource_HandsOutAnUncommittedRecordAgainAfterARestart(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(t, brokers, topic, kafkatest.Record("key-1", "value-1"), kafkatest.Record("key-2", "value-2"))
	first := newSource(t, brokers, group, topic)

	require.Equal(t, []byte("value-1"), pollOne(t, first).Value) // handed out, never committed
	closeWithin(t, first, kafkatest.Timeout)
	second := newSource(t, brokers, group, topic)

	record := pollOne(t, second)
	require.Equal(t, []byte("value-1"), record.Value)
	require.Equal(t, int64(0), record.Offset)
}

// Kafka commits a position, not single records: committing the second record
// means that the first one is done as well.
func TestSource_CommittingARecordCoversTheOnesBeforeIt(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	group := kafkatest.NewGroup(t, brokers)
	kafkatest.Produce(
		t, brokers, topic,
		kafkatest.Record("key-1", "value-1"),
		kafkatest.Record("key-2", "value-2"),
		kafkatest.Record("key-3", "value-3"),
	)
	first := newSource(t, brokers, group, topic)

	pollOne(t, first) // record 1: not committed
	commit(t, first, pollOne(t, first))
	closeWithin(t, first, kafkatest.Timeout)
	second := newSource(t, brokers, group, topic)

	record := pollOne(t, second)
	require.Equal(t, []byte("value-3"), record.Value)
	require.Equal(t, int64(2), record.Offset)
}

// A group that has never committed anything starts at the oldest record, so a
// new message-service also handles the events that were produced before it ran.
func TestSource_ANewGroupStartsAtTheBeginningOfTheTopic(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopic(t, brokers)
	kafkatest.Produce(t, brokers, topic, kafkatest.Record("key-1", "value-1"), kafkatest.Record("key-2", "value-2"))
	group := kafkatest.NewGroup(t, brokers)
	src := newSource(t, brokers, group, topic)

	record := pollOne(t, src)

	require.Equal(t, []byte("value-1"), record.Value)
	require.Equal(t, int64(0), record.Offset)
}
