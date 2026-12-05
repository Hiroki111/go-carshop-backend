package kafkasource

import (
	"context"
	"errors"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Source struct {
	client  *kgo.Client
	records []consumer.Record
}

func New(brokers []string, group, topic string) (*Source, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID("message-service"),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		return nil, err
	}

	source := &Source{
		client:  client,
		records: make([]consumer.Record, 0),
	}

	return source, nil
}

func (s *Source) Poll(ctx context.Context) (consumer.Record, error) {
	if ctx.Err() != nil {
		return consumer.Record{}, ctx.Err()
	}

	if len(s.records) == 0 {
		if err := s.refiltRecords(ctx); err != nil {
			return consumer.Record{}, err
		}
	}

	record := s.records[0]
	s.records = s.records[1:]
	return record, nil
}

func (s *Source) refiltRecords(ctx context.Context) error {
	fetches := s.client.PollFetches(ctx)

	if len(fetches.Errors()) > 0 {
		return fetches.Errors()[0].Err
	}

	if fetches.IsClientClosed() {
		return errors.New("kafka client closed when polling")
	}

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
