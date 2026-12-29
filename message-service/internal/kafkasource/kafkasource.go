package kafkasource

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Source reads one Kafka topic as a member of a consumer group and hands the
// records out one at a time. It implements consumer.Source.
//
// A record is in hand from the moment Poll returns it until the next call of
// Poll or Close. While a record is in hand, the group cannot rebalance, so a
// partition never moves to another instance while this one is still working on
// a record of it. The caller must therefore finish with a record, and commit it,
// before it calls Poll again.
//
// Poll and Commit are for a single goroutine, the consumer loop. Nothing in a
// Source is locked, and a second goroutine polling it would take records away
// from the loop and break their order. Close may be called from anywhere.
type Source struct {
	client *kgo.Client
}

// rebalanceTimeout is how long Kafka waits for a member to take part in a
// rebalance before it removes the member from the group. A member that holds a
// record cannot take part, so this must be longer than the longest time the
// consumer can spend on one record: the waits between its MaxAttempts attempts
// (75 seconds with the backoff of 5 seconds, doubling, and 5 attempts).
const rebalanceTimeout = 2 * time.Minute

// New creates the Kafka client. It doesn't connect yet: connecting and joining
// the group happen on the first Poll, so the service can start while Kafka is
// down. Auto-commit is off, so nothing counts as done until Commit says so.
func New(brokers []string, group, topic string) (*Source, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID("message-service-consumer"),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
		kgo.BlockRebalanceOnPoll(),
		kgo.RebalanceTimeout(rebalanceTimeout),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}

	source := &Source{client: client}

	return source, nil
}

// Poll returns the next record, waiting until there is one or ctx ends. It first
// lets a rebalance go ahead, which is why the previous record must be done, and
// committed, by now. Kafka's client fetches records in batches in the
// background, and Poll takes them from it one at a time. When ctx ends, the
// error wraps ctx.Err().
func (s *Source) Poll(ctx context.Context) (consumer.Record, error) {
	s.client.AllowRebalance()

	for {
		fetches := s.client.PollRecords(ctx, 1)
		if err := ctx.Err(); err != nil {
			return consumer.Record{}, fmt.Errorf("ctx done when polling records: %w", err)
		}

		fetchErrors := fetches.Errors()
		for _, fetchErr := range fetchErrors {
			log.Printf("error returned when polling records (topic %q, partition %d). Err: %v\n",
				fetchErr.Topic, fetchErr.Partition, fetchErr.Err)
		}

		if records := fetches.Records(); len(records) > 0 {
			return consumer.Record{
				Key:       records[0].Key,
				Value:     records[0].Value,
				Topic:     records[0].Topic,
				Partition: records[0].Partition,
				Offset:    records[0].Offset,
				Handle:    records[0],
			}, nil
		}
		if len(fetchErrors) > 0 {
			return consumer.Record{}, fetchErrors[0].Err
		}
	}
}

// Commit marks r, and every earlier record of its partition, as done for the
// group, so a restarted consumer continues after it. r must be a record that
// this Source's Poll returned: it carries the original Kafka record in Handle.
func (s *Source) Commit(ctx context.Context, r consumer.Record) error {
	kgoRecord, isValidRecord := r.Handle.(*kgo.Record)
	if !isValidRecord {
		return errors.New("invalid record")
	}
	return s.client.CommitRecords(ctx, kgoRecord)
}

// Close leaves the group and releases the connections. It may be called more
// than once.
func (s *Source) Close() {
	s.client.CloseAllowingRebalance()
}
