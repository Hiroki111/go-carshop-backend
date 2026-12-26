package config_test

import (
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/stretchr/testify/require"
)

// loadReplay calls config.LoadReplay on the given settings instead of the real
// environment.
func loadReplay(settings map[string]string) (config.ReplayConfig, error) {
	return config.LoadReplay(func(key string) (string, bool) {
		value, ok := settings[key]
		return value, ok
	})
}

func mustLoadReplay(t *testing.T, settings map[string]string) config.ReplayConfig {
	t.Helper()

	cfg, err := loadReplay(settings)
	require.NoError(t, err)
	return cfg
}

// Replay talks to Kafka and to nothing else. It must start without the database,
// the mail server and user-service being configured.
func TestLoadReplay_NeedsOnlyTheBrokers(t *testing.T) {
	cfg := mustLoadReplay(t, map[string]string{"KAFKA_BROKERS": "localhost:29092"})

	require.Equal(t, []string{"localhost:29092"}, cfg.KafkaBrokers)
	require.Equal(t, "orders", cfg.OrdersTopic)
	require.Equal(t, "orders.dlq", cfg.DeadLetterTopic)
	require.Equal(t, "message-service-replay", cfg.ReplayGroup)
}

func TestLoadReplay_ReadsEverySetting(t *testing.T) {
	cfg := mustLoadReplay(t, map[string]string{
		"KAFKA_BROKERS":         "kafka-1:9092,kafka-2:9092",
		"KAFKA_TOPIC":           "orders-v2",
		"KAFKA_DLQ_TOPIC":       "orders-v2.dlq",
		"KAFKA_REPLAY_GROUP_ID": "message-service-replay-blue",
	})

	require.Equal(t, []string{"kafka-1:9092", "kafka-2:9092"}, cfg.KafkaBrokers)
	require.Equal(t, "orders-v2", cfg.OrdersTopic)
	require.Equal(t, "orders-v2.dlq", cfg.DeadLetterTopic)
	require.Equal(t, "message-service-replay-blue", cfg.ReplayGroup)
}

func TestLoadReplay_ReportsAMissingBroker(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]string
	}{
		{name: "not set", settings: map[string]string{}},
		{name: "empty", settings: map[string]string{"KAFKA_BROKERS": ""}},
		{name: "only separators and spaces", settings: map[string]string{"KAFKA_BROKERS": " , ,"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadReplay(test.settings)

			var missing *config.MissingError
			require.ErrorAs(t, err, &missing)
			require.Equal(t, []string{"KAFKA_BROKERS"}, missing.Names)
			require.NotErrorIs(t, err, config.ErrInvalid)
		})
	}
}

func TestLoadReplay_BrokersAreACommaSeparatedList(t *testing.T) {
	cfg := mustLoadReplay(t, map[string]string{"KAFKA_BROKERS": " kafka-2:9092 , kafka-1:9092,, "})

	require.Equal(t, []string{"kafka-2:9092", "kafka-1:9092"}, cfg.KafkaBrokers)
}

// Reading a topic and writing to it in the same run makes no sense, and it is
// an easy mistake to make when only one of the two topics is overridden.
func TestLoadReplay_RejectsReadingAndWritingTheSameTopic(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]string
	}{
		{
			name:     "both set to the same topic",
			settings: map[string]string{"KAFKA_BROKERS": "kafka:9092", "KAFKA_TOPIC": "orders", "KAFKA_DLQ_TOPIC": "orders"},
		},
		{
			name:     "the orders topic is set to the default dead-letter topic",
			settings: map[string]string{"KAFKA_BROKERS": "kafka:9092", "KAFKA_TOPIC": "orders.dlq"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := loadReplay(test.settings)

			require.ErrorIs(t, err, config.ErrInvalid)
		})
	}
}
