package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/stretchr/testify/require"
)

// lookupFrom stands in for os.LookupEnv, so that a test sets the environment
// run sees without touching the real one.
func lookupFrom(settings map[string]string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		value, ok := settings[key]
		return value, ok
	}
}

// replaySettings are the settings for a replay of deadLetterTopic into
// ordersTopic, with the given consumer group.
func replaySettings(brokers []string, ordersTopic, deadLetterTopic, group string) map[string]string {
	return map[string]string{
		"KAFKA_BROKERS":         strings.Join(brokers, ","),
		"KAFKA_TOPIC":           ordersTopic,
		"KAFKA_DLQ_TOPIC":       deadLetterTopic,
		"KAFKA_REPLAY_GROUP_ID": group,
	}
}

func TestRun_ReportsAMissingSettingAndPrintsNothing(t *testing.T) {
	var out bytes.Buffer

	err := run(context.Background(), lookupFrom(map[string]string{}), &out)

	var missing *config.MissingError
	require.ErrorAs(t, err, &missing)
	require.Equal(t, []string{"KAFKA_BROKERS"}, missing.Names)
	require.Empty(t, out.String())
}

// This one needs no Kafka: nothing listens on port 1. A replay against a broker
// that is down must give up when its context ends, and not wait for Kafka
// forever, or Ctrl+C would be the only way out.
func TestRun_GivesUpWhenKafkaCannotBeReached(t *testing.T) {
	settings := replaySettings([]string{"127.0.0.1:1"}, "orders", "orders.dlq", "replay-test")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var out bytes.Buffer
	done := make(chan error, 1)

	go func() { done <- run(ctx, lookupFrom(settings), &out) }()

	select {
	case err := <-done:
		require.Error(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("run was still waiting 5 seconds after its context ended")
	}
}
