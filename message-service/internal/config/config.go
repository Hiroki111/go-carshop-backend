package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const redacted = "[REDACTED]"

type Config struct {
	KafkaBrokers      []string
	OrdersTopic       string
	DeadLetterTopic   string
	ConsumerGroup     string
	DatabaseDSN       string
	UserServiceURL    string
	OAuthClientID     string
	OAuthClientSecret string
	SMTPAddr          string
	MailFrom          string
}

func (c Config) String() string {
	return fmt.Sprintf(
		"{KafkaBrokers:%v OrdersTopic:%q DeadLetterTopic:%q ConsumerGroup:%q DatabaseDSN:%q UserServiceURL:%q OAuthClientID:%q OAuthClientSecret:%q SMTPAddr:%q MailFrom:%q}",
		c.KafkaBrokers,
		c.OrdersTopic,
		c.DeadLetterTopic,
		c.ConsumerGroup,
		sanitizeDSN(c.DatabaseDSN),
		c.UserServiceURL,
		c.OAuthClientID,
		redacted,
		c.SMTPAddr,
		c.MailFrom,
	)
}

func (c Config) GoString() string {
	return fmt.Sprintf(
		"config.Config{KafkaBrokers:%#v, OrdersTopic:%q, DeadLetterTopic:%q, ConsumerGroup:%q, DatabaseDSN:%q, UserServiceURL:%q, OAuthClientID:%q, OAuthClientSecret:%q, SMTPAddr:%q, MailFrom:%q}",
		c.KafkaBrokers,
		c.OrdersTopic,
		c.DeadLetterTopic,
		c.ConsumerGroup,
		sanitizeDSN(c.DatabaseDSN),
		c.UserServiceURL,
		c.OAuthClientID,
		redacted,
		c.SMTPAddr,
		c.MailFrom,
	)
}

func sanitizeDSN(dsn string) string {
	const prefix = "password="
	lower := strings.ToLower(dsn)
	idx := strings.Index(lower, prefix)
	if idx == -1 {
		return dsn
	}

	valStart := idx + len(prefix)
	if valStart >= len(dsn) {
		return dsn[:valStart] + redacted
	}

	// Handle single-quoted password values
	if dsn[valStart] == '\'' {
		endQuote := strings.IndexByte(dsn[valStart+1:], '\'')
		if endQuote != -1 {
			valEnd := valStart + 1 + endQuote + 1
			return dsn[:valStart] + "'" + redacted + "'" + dsn[valEnd:]
		}
	}

	valEnd := valStart
	for valEnd < len(dsn) && dsn[valEnd] != ' ' {
		valEnd++
	}

	return dsn[:valStart] + redacted + dsn[valEnd:]
}

type dbSetting struct {
	dbEnvKey, dsnKey, fallback string
	required                   bool
}

type setting struct {
	key      string
	dest     *string
	fallback string
	required bool
}

func Load(lookup func(key string) (string, bool)) (Config, error) {
	var cfg Config
	var missingError MissingError
	var invalidValues []string

	value, _ := lookup("KAFKA_BROKERS")
	for _, broker := range strings.Split(value, ",") {
		trimmedBroker := strings.TrimSpace(broker)
		if trimmedBroker != "" {
			cfg.KafkaBrokers = append(cfg.KafkaBrokers, trimmedBroker)
		}
	}
	if len(cfg.KafkaBrokers) == 0 {
		missingError.Names = append(missingError.Names, "KAFKA_BROKERS")
	}

	dbSettings := []dbSetting{
		{dbEnvKey: "DB_HOST", dsnKey: "host", required: true},
		{dbEnvKey: "DB_USER", dsnKey: "user", required: true},
		{dbEnvKey: "DB_PASSWORD", dsnKey: "password", required: true},
		{dbEnvKey: "DB_NAME", dsnKey: "dbname", required: true},
		{dbEnvKey: "DB_PORT", dsnKey: "port", required: true},
		{dbEnvKey: "DB_SSLMODE", dsnKey: "sslmode", fallback: "disable"},
		{dbEnvKey: "DB_TIMEZONE", dsnKey: "TimeZone", fallback: "UTC"},
	}
	dsnValues := make([]string, 0)
	for _, s := range dbSettings {
		value, _ := lookup(s.dbEnvKey)
		value = strings.TrimSpace(value)
		if s.required && value == "" {
			missingError.Names = append(missingError.Names, s.dbEnvKey)
			continue
		}
		if value == "" {
			value = s.fallback
		}
		dsnValues = append(dsnValues, s.dsnKey+"="+value)
	}
	cfg.DatabaseDSN = strings.Join(dsnValues, " ")

	value, _ = lookup("USER_SERVICE_URL")
	value = strings.TrimSpace(value)
	for len(value) > 0 && value[len(value)-1] == '/' {
		value = value[:len(value)-1]
	}

	if value == "" {
		missingError.Names = append(missingError.Names, "USER_SERVICE_URL")
	} else if !isHTTPURL(value) {
		invalidValues = append(invalidValues, fmt.Sprintf("USER_SERVICE_URL must be an http(s) URL, got %q", value))
	} else {
		cfg.UserServiceURL = value
	}

	settings := []setting{
		{key: "OAUTH_CLIENT_ID", dest: &cfg.OAuthClientID, required: true},
		{key: "OAUTH_CLIENT_SECRET", dest: &cfg.OAuthClientSecret, required: true},
		{key: "MAIL_FROM", dest: &cfg.MailFrom, required: true},
		{key: "KAFKA_TOPIC", dest: &cfg.OrdersTopic, fallback: "orders"},
		{key: "KAFKA_DLQ_TOPIC", dest: &cfg.DeadLetterTopic, fallback: "orders.dlq"},
		{key: "KAFKA_GROUP_ID", dest: &cfg.ConsumerGroup, fallback: "message-service"},
	}
	for _, s := range settings {
		value, _ = lookup(s.key)
		value = strings.TrimSpace(value)
		if value == "" {
			if s.required {
				missingError.Names = append(missingError.Names, s.key)
				continue
			}
			value = s.fallback
		}
		*s.dest = value
	}

	value, _ = lookup("SMTP_ADDR")
	value = strings.TrimSpace(value)
	host, port, err := net.SplitHostPort(value)
	if value == "" {
		missingError.Names = append(missingError.Names, "SMTP_ADDR")
	} else if err != nil || host == "" || port == "" {
		invalidValues = append(invalidValues, fmt.Sprintf("SMTP_ADDR must contain a host and a port, got %q", value))
	} else {
		cfg.SMTPAddr = value
	}

	if len(missingError.Names) != 0 {
		return Config{}, &missingError
	}
	if len(invalidValues) != 0 {
		return Config{}, fmt.Errorf("%w: %s", ErrInvalid, strings.Join(invalidValues, "; "))
	}
	return cfg, nil
}

func isHTTPURL(urlString string) bool {
	parsedURL, parsingErr := url.Parse(urlString)
	return parsingErr == nil && parsedURL.Host != "" && (parsedURL.Scheme == "http" || parsedURL.Scheme == "https")
}

var ErrInvalid = errors.New("invalid value")

type MissingError struct{ Names []string }

func (e *MissingError) Error() string {
	return fmt.Sprintf("missing settings: %s", strings.Join(e.Names, ", "))
}
