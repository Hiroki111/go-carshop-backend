package kafkareplay

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/replay"
	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Source struct {
	client  *kgo.Client
	records []consumer.Record
	topic   string
	group   string
	adm     *kadm.Client

	// wanted says where this run has to stop. It has an entry for every
	// partition that still has records to hand out. The key is the partition,
	// and the value is the offset of the last record to hand out for it: the end
	// offset the partition had when the run started, minus one. A partition is
	// removed as soon as that record has been handed out, and once the map is
	// empty there is nothing left to read.
	//
	// It is nil until the first Poll has worked it out (see start), and an empty
	// map after that means that everything has been handed out.
	wanted map[int32]int64
}

func NewSource(brokers []string, group, topic string) (*Source, error) {
	client, err := kgo.NewClient(
		kgo.SeedBrokers(brokers...),
		kgo.ClientID("message-service-dlq-replay"),
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
		kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
	)
	if err != nil {
		return nil, fmt.Errorf("create kafka client: %w", err)
	}

	adm := kadm.NewClient(client)
	source := &Source{client: client, topic: topic, group: group, adm: adm}

	return source, nil
}

// Poll hands out the next dead letter. It returns replay.ErrCaughtUp once it has
// handed out everything that was in the topic when the first Poll ran.
//
// PollFetches is the only thing that reads records, and it reads from the
// group's position, which is the last committed offset. It never says "that is
// all": at the end of the topic it waits for new records. The offsets in wanted
// are what tells Poll where to stop.
func (s *Source) Poll(ctx context.Context) (consumer.Record, error) {
	if ctx.Err() != nil {
		return consumer.Record{}, ctx.Err()
	}

	if s.wanted == nil {
		if err := s.start(ctx); err != nil {
			return consumer.Record{}, err
		}
	}

	// While wanted is not empty, Kafka holds records that this run has not
	// handed out yet, so PollFetches will return them and not wait.
	for len(s.wanted) > 0 {
		if len(s.records) == 0 {
			if err := s.refillRecords(ctx); err != nil {
				return consumer.Record{}, err
			}
			continue
		}

		record := s.records[0]
		s.records = s.records[1:]

		last, ok := s.wanted[record.Partition]
		if !ok {
			continue // this partition is already finished
		}
		if record.Offset > last {
			// last never arrived, and a record after it did, so this partition has
			// nothing more to give. The record was written after the run started.
			delete(s.wanted, record.Partition)
			continue
		}
		if record.Offset == last {
			delete(s.wanted, record.Partition)
		}
		return record, nil
	}

	return consumer.Record{}, replay.ErrCaughtUp
}

// start works out s.wanted. It makes three plain requests to Kafka, none of
// which waits for records, so it can't hang.
//
// It assumes that every offset below the end offset is a record that can be
// read. That holds for the dead-letter topic (no transactions, no compaction).
// On a topic where it didn't, Poll would wait for a record that doesn't exist.
func (s *Source) start(ctx context.Context) error {
	ends, err := s.adm.ListEndOffsets(ctx, s.topic)
	if err == nil {
		err = ends.Error() // a topic that doesn't exist is reported here
	}
	if err != nil {
		return fmt.Errorf("list the end offsets of topic %q: %w", s.topic, err)
	}
	if len(ends[s.topic]) == 0 {
		return fmt.Errorf("topic %q has no partitions", s.topic)
	}

	starts, err := s.adm.ListStartOffsets(ctx, s.topic)
	if err == nil {
		err = starts.Error()
	}
	if err != nil {
		return fmt.Errorf("list the start offsets of topic %q: %w", s.topic, err)
	}

	committed, err := s.adm.FetchOffsets(ctx, s.group)
	if err == nil {
		err = committed.Error()
	}
	if err != nil {
		return fmt.Errorf("fetch the offsets that group %q has committed: %w", s.group, err)
	}

	wanted := make(map[int32]int64)
	ends.Each(func(end kadm.ListedOffset) {
		// Where PollFetches will start in this partition: after the last
		// committed record, or at the first record if the group has never
		// committed here.
		from := int64(0)
		if start, ok := starts.Lookup(s.topic, end.Partition); ok {
			from = start.Offset
		}
		if commit, ok := committed.Lookup(s.topic, end.Partition); ok && commit.At > from {
			from = commit.At
		}

		if from < end.Offset {
			wanted[end.Partition] = end.Offset - 1
		}
	})
	s.wanted = wanted

	return nil
}

// refillRecords waits for the next batch of records. It returns an error when
// ctx is done, and when Kafka reports an error and no record came with it. An
// error next to records is only logged: those records are handed out, and a
// partition that keeps failing returns its error once the other records are gone.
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
		return fmt.Errorf("poll records: %w", err)
	}

	fetchErrors := fetches.Errors()
	for _, fetchErr := range fetchErrors {
		log.Printf("error returned when polling records. Err:%v\n", fetchErr)
	}
	if len(s.records) == 0 && len(fetchErrors) > 0 {
		return fmt.Errorf("poll records: %w", fetchErrors[0].Err)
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
