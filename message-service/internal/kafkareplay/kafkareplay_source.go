package kafkareplay

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/replay"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Source struct {
	client  *kgo.Client
	records []consumer.Record
}

const Timeout = time.Second

func NewSource(brokers []string, group, topic string) (*Source, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID("message-service-dlq"),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}

	source := &Source{client: client}

	ctx, cancel := context.WithTimeout(context.Background(), Timeout)
	defer cancel()
	if err := source.refillRecords(ctx); err != nil {
		return source, err
	}

	return source, nil
}

func (s *Source) Poll(ctx context.Context) (consumer.Record, error) {
	if ctx.Err() != nil {
		return consumer.Record{}, ctx.Err()
	}

	for len(s.records) == 0 {
		return consumer.Record{}, replay.ErrCaughtUp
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

	fetchErrors := fetches.Errors()
	for _, err := range fetchErrors {
		log.Printf("error returned when polling records. Err:%v\n", err)
	}

	return nil
}

func (s *Source) Commit(ctx context.Context, r consumer.Record) error {
	kgoRecord, isValidRecord := r.Handle.(*kgo.Record)
	if !isValidRecord {
		return errors.New("invalid record")
	}
	return s.client.CommitRecords(ctx, kgoRecord)
}

func (s *Source) Close() {
	s.client.Close()
}
