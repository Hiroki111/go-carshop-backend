-- +goose Up
CREATE TABLE processed_events (
    event_id     text PRIMARY KEY,
    processed_at timestamptz NOT NULL
);

-- +goose Down
DROP TABLE processed_events;