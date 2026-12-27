package consumer

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/processor"
)

type Consumer struct {
	src    Source
	proc   Processor
	dlq    DeadLetterer
	parker DeadLetterer
	cfg    Config
}

func New(src Source, proc Processor, dlq, parker DeadLetterer, cfg Config) *Consumer {
	return &Consumer{
		src:    src,
		proc:   proc,
		dlq:    dlq,
		parker: parker,
		cfg:    cfg,
	}
}

func (c *Consumer) Run(ctx context.Context) error {
	attempt := 0
	for ctx.Err() == nil {
		record, err := c.src.Poll(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Printf("Polling a message failed. Retrying... Err: %v\n", err)
			}
			c.wait(ctx, attempt)
			attempt++
			continue
		}
		c.handle(ctx, record)
		attempt = 0
	}
	return nil
}

func (c *Consumer) handle(ctx context.Context, record Record) {
	attempt := 0
	for ctx.Err() == nil {
		processErr := c.proc.Process(ctx, record.Value)
		if processErr == nil {
			c.commitRecord(ctx, record)
			return
		}

		if errors.Is(processErr, processor.ErrPermanent) {
			if c.publishFailedRecord(ctx, record, processErr.Error(), c.dlq) {
				c.commitRecord(ctx, record)
			}
			return
		}

		// attempt counts from 0, so this many attempts have failed so far.
		failedAttempts := attempt + 1
		if c.cfg.MaxAttempts > 0 && failedAttempts >= c.cfg.MaxAttempts {
			reason := fmt.Sprintf("gave up after %d attempts: %v", failedAttempts, processErr)
			if c.publishFailedRecord(ctx, record, reason, c.parker) {
				c.commitRecord(ctx, record)
			}
			return
		}

		if ctx.Err() == nil {
			log.Printf("Processing a message (Key:%v) failed. Retrying... Err: %v\n", string(record.Key), processErr)
		}
		c.wait(ctx, attempt)
		attempt++
	}
}

func (c *Consumer) publishFailedRecord(ctx context.Context, record Record, reason string, publisher DeadLetterer) bool {
	attempt := 0
	for ctx.Err() == nil {
		if publishErr := publisher.Publish(ctx, record.Key, record.Value, reason); publishErr != nil {
			if ctx.Err() == nil {
				log.Printf("Failed to publish a failed record (Key:%v). Retrying... Err: %v\n", string(record.Key), publishErr)
			}
			c.wait(ctx, attempt)
			attempt++
			continue
		}
		return true
	}
	return false
}

func (c *Consumer) commitRecord(ctx context.Context, record Record) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if err := c.src.Commit(ctx, record); err != nil {
		log.Printf("Committing a record failed (Key:%v). Err: %v\n", string(record.Key), err)
	}
}

func (c *Consumer) wait(ctx context.Context, attempt int) {
	var delay time.Duration
	if c.cfg.Backoff != nil {
		delay = c.cfg.Backoff(attempt)
	}
	select {
	case <-time.After(delay):
	case <-ctx.Done():
	}
}

type Record struct {
	Key, Value []byte
	Topic      string
	Partition  int32
	Offset     int64
	// Handle is whatever the Source needs to commit this record. The loop doesn't look inside.
	Handle any
}

type Source interface {
	Poll(ctx context.Context) (Record, error)
	Commit(ctx context.Context, r Record) error
}

type DeadLetterer interface {
	Publish(ctx context.Context, key, value []byte, reason string) error
}

type Processor interface {
	Process(ctx context.Context, value []byte) error
}

type Config struct {
	Backoff      func(attempt int) time.Duration
	MaxAttempts  int
	ParkingTopic string
}
