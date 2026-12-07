package config_test

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/stretchr/testify/require"
)

func TestLoad_ReadsEverySetting(t *testing.T) {
	settings := with(minimalSettings(), map[string]string{
		"KAFKA_TOPIC":     "orders-v2",
		"KAFKA_DLQ_TOPIC": "orders-v2.dlq",
		"KAFKA_GROUP_ID":  "message-service-blue",
		"DB_SSLMODE":      "require",
		"DB_TIMEZONE":     "Europe/Prague",
	})

	cfg := mustLoad(t, settings)

	require.Equal(t, []string{"localhost:29092"}, cfg.KafkaBrokers)
	require.Equal(t, "orders-v2", cfg.OrdersTopic)
	require.Equal(t, "orders-v2.dlq", cfg.DeadLetterTopic)
	require.Equal(t, "message-service-blue", cfg.ConsumerGroup)
	require.Equal(t, map[string]string{
		"host":     "localhost",
		"user":     "message_service_user",
		"password": dbPassword,
		"dbname":   "message_service",
		"port":     "5435",
		"sslmode":  "require",
		"TimeZone": "Europe/Prague",
	}, dsnPairs(t, cfg.DatabaseDSN))
	require.Equal(t, "http://localhost:8082", cfg.UserServiceURL)
	require.Equal(t, "message-service", cfg.OAuthClientID)
	require.Equal(t, clientSecret, cfg.OAuthClientSecret)
	require.Equal(t, "localhost:1025", cfg.SMTPAddr)
	require.Equal(t, "carshop@example.com", cfg.MailFrom)
}

func TestLoad_OptionalSettingsHaveDefaults(t *testing.T) {
	cfg := mustLoad(t, minimalSettings())

	require.Equal(t, "orders", cfg.OrdersTopic)
	require.Equal(t, "orders.dlq", cfg.DeadLetterTopic)
	require.Equal(t, "message-service", cfg.ConsumerGroup)
	pairs := dsnPairs(t, cfg.DatabaseDSN)
	require.Equal(t, "disable", pairs["sslmode"])
	require.Equal(t, "UTC", pairs["TimeZone"])
}

func TestLoad_BrokersAreACommaSeparatedList(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		brokers []string
	}{
		{name: "one broker", value: "kafka:9092", brokers: []string{"kafka:9092"}},
		{name: "several brokers, in the order given", value: "kafka-2:9092,kafka-1:9092", brokers: []string{"kafka-2:9092", "kafka-1:9092"}},
		{name: "spaces around the brokers", value: " kafka-1:9092 , kafka-2:9092 ", brokers: []string{"kafka-1:9092", "kafka-2:9092"}},
		{name: "empty entries are dropped", value: "kafka-1:9092,, kafka-2:9092,", brokers: []string{"kafka-1:9092", "kafka-2:9092"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := mustLoad(t, with(minimalSettings(), map[string]string{"KAFKA_BROKERS": test.value}))

			require.Equal(t, test.brokers, cfg.KafkaBrokers)
		})
	}
}

func TestLoad_ReportsAMissingSetting(t *testing.T) {
	for _, key := range requiredSettings {
		t.Run(key, func(t *testing.T) {
			_, err := load(without(minimalSettings(), key))

			var missing *config.MissingError
			require.ErrorAs(t, err, &missing)
			require.Equal(t, []string{key}, missing.Names)
			require.NotErrorIs(t, err, config.ErrInvalid, "a setting that is absent is not one with a bad value")
		})
	}
}

// Someone setting up the service should learn everything that is missing from
// one failed start, and not one setting per attempt.
func TestLoad_ReportsEveryMissingSettingAtOnce(t *testing.T) {
	_, err := load(map[string]string{})

	var missing *config.MissingError
	require.ErrorAs(t, err, &missing)
	want := slices.Clone(requiredSettings)
	slices.Sort(want)
	require.Equal(t, want, sortedNames(missing))
	require.NotErrorIs(t, err, config.ErrInvalid, "settings that are absent are not settings with a bad value")
}

func TestLoad_ASettingThatIsSetButEmptyIsMissing(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "empty broker list", key: "KAFKA_BROKERS", value: ""},
		{name: "only separators in the broker list", key: "KAFKA_BROKERS", value: " , ,"},
		{name: "empty client secret", key: "OAUTH_CLIENT_SECRET", value: ""},
		{name: "blank database password", key: "DB_PASSWORD", value: "   "},
		{name: "empty mail sender", key: "MAIL_FROM", value: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := load(with(minimalSettings(), map[string]string{test.key: test.value}))

			var missing *config.MissingError
			require.ErrorAs(t, err, &missing)
			require.Equal(t, []string{test.key}, missing.Names)
			require.NotErrorIs(t, err, config.ErrInvalid)
		})
	}
}

func TestLoad_RejectsAValueTheServiceCouldNotUse(t *testing.T) {
	tests := []struct {
		name  string
		key   string
		value string
	}{
		{name: "mail server address without a port", key: "SMTP_ADDR", value: "localhost"},
		{name: "mail server address with an empty port", key: "SMTP_ADDR", value: "localhost:"},
		{name: "mail server address without a host", key: "SMTP_ADDR", value: ":1025"},
		{name: "user-service address without a scheme", key: "USER_SERVICE_URL", value: "localhost:8082"},
		{name: "user-service address with a service name and a port only", key: "USER_SERVICE_URL", value: "user-service:8082"},
		{name: "user-service address that is not http", key: "USER_SERVICE_URL", value: "ftp://user-service:8082"},
		{name: "user-service address without a host", key: "USER_SERVICE_URL", value: "http://"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := load(with(minimalSettings(), map[string]string{test.key: test.value}))

			require.ErrorIs(t, err, config.ErrInvalid)
			var missing *config.MissingError
			require.False(t, errors.As(err, &missing), "a setting that is set is not missing: %v", err)
		})
	}
}

// A missing setting is reported even when another value is also wrong, so that
// fixing the one the error names doesn't just reveal the next problem.
func TestLoad_ReportsAMissingSettingEvenWhenAnotherValueIsInvalid(t *testing.T) {
	settings := without(with(minimalSettings(), map[string]string{"USER_SERVICE_URL": "localhost:8082"}), "DB_HOST")

	_, err := load(settings)

	var missing *config.MissingError
	require.ErrorAs(t, err, &missing)
	require.Equal(t, []string{"DB_HOST"}, missing.Names)
	require.NotErrorIs(t, err, config.ErrInvalid)
}

func TestLoad_ReportsEveryInvalidValueAtOnce(t *testing.T) {
	_, err := load(with(minimalSettings(), map[string]string{
		"USER_SERVICE_URL": "localhost:8082",
		"SMTP_ADDR":        "localhost",
	}))

	require.ErrorIs(t, err, config.ErrInvalid)
	require.ErrorContains(t, err, "USER_SERVICE_URL")
	require.ErrorContains(t, err, "SMTP_ADDR")
}

func TestLoad_AcceptsTheUsualAddresses(t *testing.T) {
	tests := []struct {
		key   string
		value string
	}{
		{key: "SMTP_ADDR", value: "localhost:1025"},
		{key: "SMTP_ADDR", value: "mailpit:1025"},
		{key: "SMTP_ADDR", value: "smtp.example.com:587"},
		{key: "SMTP_ADDR", value: "[::1]:1025"},
		{key: "USER_SERVICE_URL", value: "http://localhost:8082"},
		{key: "USER_SERVICE_URL", value: "http://user-service:8082"},
		{key: "USER_SERVICE_URL", value: "https://users.example.com"},
	}

	for _, test := range tests {
		t.Run(test.key+"="+test.value, func(t *testing.T) {
			_, err := load(with(minimalSettings(), map[string]string{test.key: test.value}))

			require.NoError(t, err)
		})
	}
}

// The token address is made by adding a path to this one, and a slash left at
// the end would make that path start with two.
func TestLoad_UserServiceURLHasNoTrailingSlash(t *testing.T) {
	tests := []struct {
		value string
		want  string
	}{
		{value: "http://user-service:8082", want: "http://user-service:8082"},
		{value: "http://user-service:8082/", want: "http://user-service:8082"},
		{value: "http://user-service:8082//", want: "http://user-service:8082"},
	}

	for _, test := range tests {
		t.Run(test.value, func(t *testing.T) {
			cfg := mustLoad(t, with(minimalSettings(), map[string]string{"USER_SERVICE_URL": test.value}))

			require.Equal(t, test.want, cfg.UserServiceURL)
		})
	}
}

// The service is expected to log its configuration when it starts, so printing
// it, in any of the usual ways, must not give a secret away.
func TestConfig_PrintingItDoesNotRevealSecrets(t *testing.T) {
	cfg := mustLoad(t, minimalSettings())

	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		t.Run(verb, func(t *testing.T) {
			require.NotContains(t, fmt.Sprintf(verb, cfg), clientSecret)
			require.NotContains(t, fmt.Sprintf(verb, cfg), dbPassword)
			require.NotContains(t, fmt.Sprintf(verb, &cfg), clientSecret)
			require.NotContains(t, fmt.Sprintf(verb, &cfg), dbPassword)
		})
	}
}
