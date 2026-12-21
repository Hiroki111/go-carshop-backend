package replay_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/Hiroki111/go-carshop-backend/message-service/internal/replay"
)

var errBroker = errors.New("broker unavailable")

// journal records, in order, what replay does to its collaborators. The tests
// assert on it, because the order of "publish" and "commit" is the point of the
// whole program.
//
// Entries look like "publish value-1" and "commit value-1". An attempt that
// failed gets " (failed)" appended, and a publish that was still waiting when
// the context ended gets " (cancelled)".
type journal struct {
	mu      sync.Mutex
	entries []string
}

func (j *journal) add(format string, args ...any) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.entries = append(j.entries, fmt.Sprintf(format, args...))
}

func (j *journal) Entries() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.entries)
}

// record builds a dead letter. Its value is its ID, which is also how the
// journal names it, and its key is "key-" and the ID.
func record(id string) consumer.Record {
	return consumer.Record{Key: []byte("key-" + id), Value: []byte(id)}
}

// fakeSource stands in for the dead-letter topic. Poll hands out the queued
// records one by one. When the queue is empty it returns pollErr, or
// replay.ErrCaughtUp if pollErr is nil, like a real source that has reached the
// end of the topic.
type fakeSource struct {
	journal *journal
	queue   []consumer.Record

	pollErr   error
	commitErr error
}

func (s *fakeSource) Poll(ctx context.Context) (consumer.Record, error) {
	if len(s.queue) == 0 {
		if s.pollErr != nil {
			return consumer.Record{}, s.pollErr
		}
		return consumer.Record{}, replay.ErrCaughtUp
	}
	next := s.queue[0]
	s.queue = s.queue[1:]
	return next, nil
}

func (s *fakeSource) Commit(ctx context.Context, r consumer.Record) error {
	if s.commitErr != nil {
		s.journal.add("commit %s (failed)", r.Value)
		return s.commitErr
	}
	s.journal.add("commit %s", r.Value)
	return nil
}

// sentMessage is what the publisher was given.
type sentMessage struct {
	Key, Value string
}

// fakePublisher stands in for the orders topic. A value listed in failOn makes
// Publish fail with err; a value listed in blockOn makes it wait until the
// context ends, like a broker that doesn't answer.
type fakePublisher struct {
	journal *journal
	failOn  string
	err     error
	blockOn string

	sent []sentMessage
}

func (p *fakePublisher) Publish(ctx context.Context, key, value []byte) error {
	name := string(value)
	switch name {
	case p.blockOn:
		p.journal.add("publish %s (waiting)", name)
		<-ctx.Done()
		p.journal.add("publish %s (cancelled)", name)
		return ctx.Err()
	case p.failOn:
		p.journal.add("publish %s (failed)", name)
		return p.err
	}
	p.journal.add("publish %s", name)
	p.sent = append(p.sent, sentMessage{Key: string(key), Value: name})
	return nil
}

// setup returns a source holding the given dead letters, a publisher, and the
// journal both write to.
func setup(ids ...string) (*fakeSource, *fakePublisher, *journal) {
	j := &journal{}
	src := &fakeSource{journal: j}
	for _, id := range ids {
		src.queue = append(src.queue, record(id))
	}
	return src, &fakePublisher{journal: j}, j
}
