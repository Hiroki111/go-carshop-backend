package kafkasource

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Source reads one Kafka topic as a member of a consumer group and hands the
// records out one at a time. It implements consumer.Source.
//
// Poll and Commit are for a single goroutine, the consumer loop. Nothing in a
// Source is locked, and a second goroutine polling it would take records away
// from the loop and break their order. Close may be called from anywhere.
type Source struct {
	client  *kgo.Client
	records []consumer.Record
}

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
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}

	source := &Source{client: client}

	return source, nil
}

// Poll returns the next record, waiting until there is one or ctx ends. Records
// are fetched in batches and kept until they are handed out. When ctx ends, the
// error wraps ctx.Err().
func (s *Source) Poll(ctx context.Context) (consumer.Record, error) {
	if ctx.Err() != nil {
		return consumer.Record{}, ctx.Err()
	}

	for len(s.records) == 0 {
		if err := ctx.Err(); err != nil {
			return consumer.Record{}, err
		}
		if err := s.refillRecords(ctx); err != nil {
			return consumer.Record{}, err
		}
	}

	record := s.records[0]
	s.records = s.records[1:]
	return record, nil
}

func (s *Source) refillRecords(ctx context.Context) error {
	fetches := s.client.PollFetches(ctx)

	for _, record := range fetches.Records() {
		s.records = append(s.records, consumer.Record{
			Key:       record.Key,
			Value:     record.Value,
			Topic:     record.Topic,
			Partition: record.Partition,
			Offset:    record.Offset,
			Handle:    record,
		})
	}

	if err := ctx.Err(); err != nil {
		return fmt.Errorf("ctx done when polling records: %w", err)
	}

	fetchErrors := fetches.Errors()

	for _, err := range fetchErrors {
		log.Printf("error returned when polling records. Err:%v\n", err)
	}

	if len(s.records) == 0 && len(fetchErrors) > 0 {
		return fetchErrors[0].Err
	}

	return nil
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
	s.client.Close()
}
