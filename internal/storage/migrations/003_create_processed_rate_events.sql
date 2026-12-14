-- +goose Up
CREATE TABLE IF NOT EXISTS processed_rate_events (
    event_id VARCHAR(128) PRIMARY KEY,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- +goose Down
DROP TABLE IF EXISTS processed_rate_events;
