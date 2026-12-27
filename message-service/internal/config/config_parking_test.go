package config_test

import (
	"errors"
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/stretchr/testify/require"
)

func TestLoad_ParkingSettingsHaveDefaults(t *testing.T) {
	cfg := mustLoad(t, minimalSettings())

	require.Equal(t, "orders.parked", cfg.ParkingTopic)
	require.Equal(t, 5, cfg.MaxAttempts)
}

func TestLoad_ReadsTheParkingSettings(t *testing.T) {
	tests := []struct {
		name         string
		attempts     string
		wantAttempts int
	}{
		{name: "a whole number", attempts: "8", wantAttempts: 8},
		{name: "one attempt is allowed", attempts: "1", wantAttempts: 1},
		{name: "spaces around the number", attempts: " 8 ", wantAttempts: 8},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := mustLoad(t, with(minimalSettings(), map[string]string{
				"KAFKA_PARKING_TOPIC": "orders-v2.parked",
				"KAFKA_MAX_ATTEMPTS":  test.attempts,
			}))

			require.Equal(t, "orders-v2.parked", cfg.ParkingTopic)
			require.Equal(t, test.wantAttempts, cfg.MaxAttempts)
		})
	}
}

// An empty value is how a setting that is not wanted looks in a .env file, as
// for the other optional settings, so it means the default.
func TestLoad_AnEmptyParkingSettingMeansTheDefault(t *testing.T) {
	cfg := mustLoad(t, with(minimalSettings(), map[string]string{
		"KAFKA_PARKING_TOPIC": "",
		"KAFKA_MAX_ATTEMPTS":  "  ",
	}))

	require.Equal(t, "orders.parked", cfg.ParkingTopic)
	require.Equal(t, 5, cfg.MaxAttempts)
}

// A limit below one would mean "never try", and a limit that is not a number
// means nothing; either way the service must refuse to start, not guess.
func TestLoad_RejectsAMaxAttemptsThatIsNotAWholeNumberOfAtLeastOne(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "a word", value: "many"},
		{name: "a decimal number", value: "2.5"},
		{name: "a number followed by a word", value: "5x"},
		{name: "zero", value: "0"},
		{name: "a negative number", value: "-3"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := load(with(minimalSettings(), map[string]string{"KAFKA_MAX_ATTEMPTS": test.value}))

			require.ErrorIs(t, err, config.ErrInvalid)
			require.ErrorContains(t, err, "KAFKA_MAX_ATTEMPTS")
			var missing *config.MissingError
			require.False(t, errors.As(err, &missing), "a setting that is set is not missing: %v", err)
		})
	}
}

func TestLoad_ReportsAnInvalidMaxAttemptsTogetherWithTheOtherInvalidValues(t *testing.T) {
	_, err := load(with(minimalSettings(), map[string]string{
		"KAFKA_MAX_ATTEMPTS": "many",
		"SMTP_ADDR":          "localhost",
	}))

	require.ErrorIs(t, err, config.ErrInvalid)
	require.ErrorContains(t, err, "KAFKA_MAX_ATTEMPTS")
	require.ErrorContains(t, err, "SMTP_ADDR")
}

// With two topics of the same name a record would be published to the topic it
// was read from, or two kinds of problem would be mixed in one topic.
func TestLoad_RejectsTopicsThatShareAName(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]string
	}{
		{
			name:     "orders and dead letters",
			settings: map[string]string{"KAFKA_TOPIC": "shared", "KAFKA_DLQ_TOPIC": "shared"},
		},
		{
			name:     "orders and parked",
			settings: map[string]string{"KAFKA_TOPIC": "shared", "KAFKA_PARKING_TOPIC": "shared"},
		},
		{
			name:     "dead letters and parked",
			settings: map[string]string{"KAFKA_DLQ_TOPIC": "shared", "KAFKA_PARKING_TOPIC": "shared"},
		},
		{
			name:     "an orders topic named like the default parking topic",
			settings: map[string]string{"KAFKA_TOPIC": "orders.parked"},
		},
		{
			name:     "a dead-letter topic named like the default parking topic",
			settings: map[string]string{"KAFKA_DLQ_TOPIC": "orders.parked"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := load(with(minimalSettings(), test.settings))

			require.ErrorIs(t, err, config.ErrInvalid)
		})
	}
}

func TestLoad_AcceptsThreeDifferentTopics(t *testing.T) {
	cfg := mustLoad(t, with(minimalSettings(), map[string]string{
		"KAFKA_TOPIC":         "a",
		"KAFKA_DLQ_TOPIC":     "b",
		"KAFKA_PARKING_TOPIC": "c",
	}))

	require.Equal(t, []string{"a", "b", "c"}, []string{cfg.OrdersTopic, cfg.DeadLetterTopic, cfg.ParkingTopic})
}
