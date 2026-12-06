package config_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/config"
	"github.com/stretchr/testify/require"
)

// Distinctive values, so that a test can look for them in a printed config.
const (
	clientSecret = "s3cr3t-client-value"
	dbPassword   = "s3cr3t-db-value"
)

// requiredSettings are the settings that have no default.
var requiredSettings = []string{
	"KAFKA_BROKERS",
	"DB_HOST", "DB_USER", "DB_PASSWORD", "DB_NAME", "DB_PORT",
	"USER_SERVICE_URL", "OAUTH_CLIENT_ID", "OAUTH_CLIENT_SECRET",
	"SMTP_ADDR", "MAIL_FROM",
}

// minimalSettings holds exactly the required settings, so every optional one
// takes its default.
func minimalSettings() map[string]string {
	return map[string]string{
		"KAFKA_BROKERS":       "localhost:29092",
		"DB_HOST":             "localhost",
		"DB_USER":             "message_service_user",
		"DB_PASSWORD":         dbPassword,
		"DB_NAME":             "message_service",
		"DB_PORT":             "5435",
		"USER_SERVICE_URL":    "http://localhost:8082",
		"OAUTH_CLIENT_ID":     "message-service",
		"OAUTH_CLIENT_SECRET": clientSecret,
		"SMTP_ADDR":           "localhost:1025",
		"MAIL_FROM":           "carshop@example.com",
	}
}

// with returns a copy of settings with the given values added or replaced.
func with(settings map[string]string, changes map[string]string) map[string]string {
	changed := maps.Clone(settings)
	maps.Copy(changed, changes)
	return changed
}

// without returns a copy of settings with the given setting not set at all.
func without(settings map[string]string, key string) map[string]string {
	changed := maps.Clone(settings)
	delete(changed, key)
	return changed
}

// load calls config.Load on the given settings instead of the real environment.
func load(settings map[string]string) (config.Config, error) {
	return config.Load(func(key string) (string, bool) {
		value, ok := settings[key]
		return value, ok
	})
}

func mustLoad(t *testing.T, settings map[string]string) config.Config {
	t.Helper()

	cfg, err := load(settings)
	require.NoError(t, err)
	return cfg
}

// dsnPairs reads a database DSN of the form "key=value key=value ..." into a
// map, so that a test doesn't depend on the order of the keys.
func dsnPairs(t *testing.T, dsn string) map[string]string {
	t.Helper()

	pairs := map[string]string{}
	for _, field := range strings.Fields(dsn) {
		key, value, ok := strings.Cut(field, "=")
		require.True(t, ok, "%q is not key=value", field)
		pairs[key] = value
	}
	return pairs
}

// sortedNames returns the names a MissingError holds, in a fixed order.
func sortedNames(missing *config.MissingError) []string {
	names := slices.Clone(missing.Names)
	slices.Sort(names)
	return names
}
