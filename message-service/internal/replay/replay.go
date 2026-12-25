package replay

import (
	"context"
	"errors"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
)

type Source interface {
	Poll(ctx context.Context) (consumer.Record, error)
	Commit(ctx context.Context, record consumer.Record) error
}

type Publisher interface {
	Publish(ctx context.Context, key, value []byte) error
}

func Run(ctx context.Context, src Source, dst Publisher) (int, error) {
	publishedRecord := 0

	for ctx.Err() == nil {
		record, pollErr := src.Poll(ctx)
		if pollErr != nil {
			if errors.Is(pollErr, ErrCaughtUp) {
				return publishedRecord, nil
			}
			return publishedRecord, pollErr
		}

		publishErr := dst.Publish(ctx, record.Key, record.Value)
		if publishErr != nil {
			return publishedRecord, publishErr
		}
		publishedRecord++

		commitErr := src.Commit(ctx, record)
		if commitErr != nil {
			return publishedRecord, commitErr
		}
	}

	return publishedRecord, ctx.Err()
}
