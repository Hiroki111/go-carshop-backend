-- +goose Up
ALTER TABLE processed_events
    ADD COLUMN order_id    bigint      NOT NULL DEFAULT 0,
    ADD COLUMN occurred_at timestamptz NOT NULL DEFAULT 'epoch';

ALTER TABLE processed_events
    ALTER COLUMN order_id    DROP DEFAULT,
    ALTER COLUMN occurred_at DROP DEFAULT;

CREATE INDEX processed_events_order_id_occurred_at_idx
    ON processed_events (order_id, occurred_at);

-- +goose Down
DROP INDEX processed_events_order_id_occurred_at_idx;
ALTER TABLE processed_events
    DROP COLUMN order_id,
    DROP COLUMN occurred_at;