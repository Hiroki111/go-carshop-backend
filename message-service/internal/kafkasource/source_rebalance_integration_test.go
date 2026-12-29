//go:build integration

package kafkasource_test

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkasource"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/kafkatest"
	"github.com/stretchr/testify/require"
	"github.com/twmb/franz-go/pkg/kgo"
)

// These tests run two message-service instances, here two sources in one
// consumer group, over a topic with several partitions. The group shares the
// partitions between its members, and moves one from a member to another
// whenever a member joins or leaves. That is a rebalance.
//
// The rule to keep: a partition changes hands only while its old owner holds no
// record of it. Otherwise both members would process the same records. A record
// is "in hand" from the moment Poll returns it until the next call of Poll.

const (
	partitions          = 3
	recordsPerPartition = 5

	// rebalanceHold is how long a test keeps a record in hand while another
	// member tries to join, before it decides that the join has been held back.
	// A rebalance takes a few seconds on a real broker (a member notices it by
	// a heartbeat, every 3 seconds), so a shorter hold would not tell a held
	// back rebalance from a slow one.
	rebalanceHold = 8 * time.Second
)

// handler does what the consumer loop does with a source, without the
// processing: it polls a record, remembers it, and commits it.
type handler struct {
	mu           sync.Mutex
	received     []consumer.Record
	commitErrors []error
	stop         func()
}

// startHandling starts the loop. It is stopped when the test ends, before the
// source is closed, or earlier by calling stop.
func startHandling(t *testing.T, src *kafkasource.Source) *handler {
	t.Helper()

	h := &handler{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		for ctx.Err() == nil {
			record, err := src.Poll(ctx)
			if err != nil {
				time.Sleep(10 * time.Millisecond) // a failing Poll must not turn this loop into a busy one
				continue
			}
			commitCtx, cancelCommit := context.WithTimeout(context.Background(), kafkatest.Timeout)
			commitErr := src.Commit(commitCtx, record)
			cancelCommit()

			h.mu.Lock()
			h.received = append(h.received, record)
			if commitErr != nil {
				h.commitErrors = append(h.commitErrors, commitErr)
			}
			h.mu.Unlock()
		}
	}()

	var once sync.Once
	h.stop = func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
	t.Cleanup(h.stop)
	return h
}

func (h *handler) Received() []consumer.Record {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.received)
}

func (h *handler) CommitErrors() []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.commitErrors)
}

// id names a record the way the tests compare them: "partition:offset".
func id(record consumer.Record) string {
	return fmt.Sprintf("%d:%d", record.Partition, record.Offset)
}

func ids(records ...consumer.Record) []string {
	names := make([]string, len(records))
	for i, record := range records {
		names[i] = id(record)
	}
	return names
}

// produceEvenly puts recordsPerPartition records into every partition of the
// topic and returns their ids, which are all the ids a test should see.
func produceEvenly(t *testing.T, brokers []string, topic string) []string {
	t.Helper()

	var all []string
	for partition := int32(0); partition < partitions; partition++ {
		records := make([]*kgo.Record, recordsPerPartition)
		for i := range records {
			records[i] = kafkatest.Record(fmt.Sprintf("key-%d-%d", partition, i), fmt.Sprintf("value-%d-%d", partition, i))
			all = append(all, fmt.Sprintf("%d:%d", partition, i))
		}
		kafkatest.ProduceTo(t, brokers, topic, partition, records...)
	}
	return all
}

// requireEachRecordOnce checks that the ids are exactly the expected ones: none
// missing, and none handed out twice, which is the point of these tests.
func requireEachRecordOnce(t *testing.T, want, got []string) {
	t.Helper()

	want = slices.Clone(want)
	got = slices.Clone(got)
	slices.Sort(want)
	slices.Sort(got)
	require.Equal(t, want, got, "every record is handed out once, to one member")
}

// closeWithin closes the source and fails the test, without stopping it, if
// that takes longer than the limit. A source that is closed while it is
// blocking a rebalance would otherwise hang the test run.
func closeWithin(t *testing.T, src *kafkasource.Source, limit time.Duration) {
	t.Helper()

	closed := make(chan struct{})
	go func() {
		src.Close()
		close(closed)
	}()
	select {
	case <-closed:
	case <-time.After(limit):
		t.Errorf("Close did not return within %v", limit)
	}
}

// Two instances that are both waiting for records share the work: the topic
// has three partitions, and each instance reads some of them. Waiting for a
// record must not hold up a rebalance, or the second instance would never get
// a partition.
func TestSource_TwoMembersShareATopic(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopicWithPartitions(t, brokers, partitions)
	group := kafkatest.NewGroup(t, brokers)
	first := newSource(t, brokers, group, topic)
	second := newSource(t, brokers, group, topic)
	firstHandler := startHandling(t, first)
	secondHandler := startHandling(t, second)
	kafkatest.WaitForMembers(t, brokers, group, 2) // both are in, and the partitions are shared out
	want := produceEvenly(t, brokers, topic)

	require.Eventually(t, func() bool {
		return len(firstHandler.Received())+len(secondHandler.Received()) == len(want)
	}, kafkatest.Timeout, 50*time.Millisecond, "waiting for %d records", len(want))
	firstHandler.stop()
	secondHandler.stop()

	requireEachRecordOnce(t, want, append(ids(firstHandler.Received()...), ids(secondHandler.Received()...)...))
	require.NotEmpty(t, firstHandler.Received(), "the first instance reads some partitions")
	require.NotEmpty(t, secondHandler.Received(), "the second instance reads some partitions")
	require.Empty(t, firstHandler.CommitErrors())
	require.Empty(t, secondHandler.CommitErrors())
}

// The core of it. While an instance holds a record, a second instance that
// joins the group must not be given a partition: the record's partition could
// be among them, and both would handle the record. Once the first instance asks
// for its next record, the rebalance goes ahead, and the records are shared.
func TestSource_ARebalanceWaitsForTheRecordInHand(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopicWithPartitions(t, brokers, partitions)
	group := kafkatest.NewGroup(t, brokers)
	want := produceEvenly(t, brokers, topic)
	first := newSource(t, brokers, group, topic)
	inHand := pollOne(t, first)
	second := newSource(t, brokers, group, topic)
	secondHandler := startHandling(t, second)

	time.Sleep(rebalanceHold)

	require.Empty(t, secondHandler.Received(),
		"the second instance was handed %v while the first still holds %s", ids(secondHandler.Received()...), id(inHand))

	commit(t, first, inHand)
	firstHandler := startHandling(t, first) // its first Poll lets the rebalance go ahead
	require.Eventually(t, func() bool {
		return 1+len(firstHandler.Received())+len(secondHandler.Received()) == len(want)
	}, kafkatest.Timeout, 50*time.Millisecond, "waiting for the other %d records", len(want)-1)
	firstHandler.stop()
	secondHandler.stop()

	got := append([]string{id(inHand)}, ids(firstHandler.Received()...)...)
	requireEachRecordOnce(t, want, append(got, ids(secondHandler.Received()...)...))
	require.NotEmpty(t, secondHandler.Received(), "the second instance got its partitions in the end")
	require.Empty(t, firstHandler.CommitErrors())
	require.Empty(t, secondHandler.CommitErrors())
}

// An instance that is stopped while it holds a record must be able to leave the
// group. Close, like every Poll, would otherwise wait for the instance to allow
// the rebalance that its own leaving causes.
func TestSource_CloseDoesNotWaitForTheRecordInHand(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopicWithPartitions(t, brokers, partitions)
	group := kafkatest.NewGroup(t, brokers)
	produceEvenly(t, brokers, topic)
	src, err := kafkasource.New(brokers, group, topic) // not newSource: a Close that hangs must not hang the cleanup too
	require.NoError(t, err)
	pollOne(t, src)

	closeWithin(t, src, 10*time.Second)
}

// The record that was in hand when its instance stopped was never committed, so
// another member of the group receives it: at least once, as before.
func TestSource_AnotherMemberGetsTheRecordThatWasInHandWhenAnInstanceStopped(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopicWithPartitions(t, brokers, partitions)
	group := kafkatest.NewGroup(t, brokers)
	produceEvenly(t, brokers, topic)
	first, err := kafkasource.New(brokers, group, topic)
	require.NoError(t, err)
	inHand := pollOne(t, first)
	second := newSource(t, brokers, group, topic)
	secondHandler := startHandling(t, second)

	closeWithin(t, first, 10*time.Second)

	require.Eventually(t, func() bool {
		return slices.Contains(ids(secondHandler.Received()...), id(inHand))
	}, kafkatest.Timeout, 50*time.Millisecond, "waiting for %s, which was never committed", id(inHand))
}

// A source reads several partitions, and what it hands out within each of them
// is in the order of the partition.
func TestSource_HandsOutEachPartitionInOrder(t *testing.T) {
	brokers := kafkatest.Brokers(t)
	topic := kafkatest.NewTopicWithPartitions(t, brokers, partitions)
	group := kafkatest.NewGroup(t, brokers)
	want := produceEvenly(t, brokers, topic)
	src := newSource(t, brokers, group, topic)

	offsets := map[int32][]int64{}
	var got []string
	for range want {
		record := pollOne(t, src)
		offsets[record.Partition] = append(offsets[record.Partition], record.Offset)
		got = append(got, id(record))
		commit(t, src, record)
	}

	requireEachRecordOnce(t, want, got)
	for partition := int32(0); partition < partitions; partition++ {
		require.Equal(t, []int64{0, 1, 2, 3, 4}, offsets[partition], "partition %d", partition)
	}
}
