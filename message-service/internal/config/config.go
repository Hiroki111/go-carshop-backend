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

	valEnd := valStart
	for valEnd < len(dsn) && dsn[valEnd] != ' ' {
		valEnd++
	}

	return dsn[:valStart] + redacted + dsn[valEnd:]
}

type mapDBEnvKeyToDSNKey struct {
	DBEnvKey, DSNKey, defaultValue string
	required                       bool
}

func Load(lookup func(key string) (string, bool)) (Config, error) {
	var config Config
	var missingError MissingError

	value, _ := lookup("KAFKA_BROKERS")
	value = strings.TrimSpace(value)
	for _, broker := range strings.Split(value, ",") {
		trimedBroker := strings.TrimSpace(broker)
		if trimedBroker != "" {
			config.KafkaBrokers = append(config.KafkaBrokers, trimedBroker)
		}
	}
	if len(config.KafkaBrokers) == 0 {
		missingError.Names = append(missingError.Names, "KAFKA_BROKERS")
	}

	keyMaps := []mapDBEnvKeyToDSNKey{
		{DBEnvKey: "DB_HOST", DSNKey: "host", required: true},
		{DBEnvKey: "DB_USER", DSNKey: "user", required: true},
		{DBEnvKey: "DB_PASSWORD", DSNKey: "password", required: true},
		{DBEnvKey: "DB_NAME", DSNKey: "dbname", required: true},
		{DBEnvKey: "DB_PORT", DSNKey: "port", required: true},
		{DBEnvKey: "DB_SSLMODE", DSNKey: "sslmode", defaultValue: "disable"},
		{DBEnvKey: "DB_TIMEZONE", DSNKey: "TimeZone", defaultValue: "UTC"},
	}
	dbSettings := make([]string, 0)
	for _, keyMap := range keyMaps {
		value, _ := lookup(keyMap.DBEnvKey)
		value = strings.TrimSpace(value)
		if keyMap.required && value == "" {
			missingError.Names = append(missingError.Names, keyMap.DBEnvKey)
			continue
		}
		if !keyMap.required && value == "" {
			value = keyMap.defaultValue
		}
		dbSettings = append(dbSettings, keyMap.DSNKey+"="+value)
	}

	var sb strings.Builder
	for i, dbSetting := range dbSettings {
		sb.WriteString(dbSetting)
		if i < len(dbSettings)-1 {
			sb.WriteString(" ")
		}
	}
	config.DatabaseDSN = sb.String()

	value, _ = lookup("USER_SERVICE_URL")
	value = strings.TrimSpace(value)
	for len(value) > 0 && value[len(value)-1] == '/' {
		value = value[:len(value)-1]
	}

	parsedUrl, parsingErr := url.Parse(value)
	if value == "" {
		missingError.Names = append(missingError.Names, "USER_SERVICE_URL")
	} else if parsingErr != nil || parsedUrl.Host == "" || (parsedUrl.Scheme != "http" && parsedUrl.Scheme != "https") {
		return Config{}, fmt.Errorf("%w: USER_SERVICE_URL must be an http(s) URL, got %q", ErrInvalid, value)
	} else {
		config.UserServiceURL = value
	}

	value, _ = lookup("OAUTH_CLIENT_ID")
	value = strings.TrimSpace(value)
	if value == "" {
		missingError.Names = append(missingError.Names, "OAUTH_CLIENT_ID")
	} else {
		config.OAuthClientID = value
	}

	value, _ = lookup("OAUTH_CLIENT_SECRET")
	value = strings.TrimSpace(value)
	if value == "" {
		missingError.Names = append(missingError.Names, "OAUTH_CLIENT_SECRET")
	} else {
		config.OAuthClientSecret = value
	}

	value, _ = lookup("SMTP_ADDR")
	value = strings.TrimSpace(value)
	host, port, err := net.SplitHostPort(value)
	if value == "" {
		missingError.Names = append(missingError.Names, "SMTP_ADDR")
	} else if err != nil || host == "" || port == "" {
		return Config{}, fmt.Errorf("%w: SMTP_ADDR must contain a host and a port, got %q", ErrInvalid, value)
	} else {
		config.SMTPAddr = value
	}

	value, _ = lookup("MAIL_FROM")
	value = strings.TrimSpace(value)
	if value == "" {
		missingError.Names = append(missingError.Names, "MAIL_FROM")
	} else {
		config.MailFrom = value
	}

	value, _ = lookup("KAFKA_TOPIC")
	value = strings.TrimSpace(value)
	if value == "" {
		value = "orders"
	}
	config.OrdersTopic = value

	value, _ = lookup("KAFKA_DLQ_TOPIC")
	value = strings.TrimSpace(value)
	if value == "" {
		value = "orders.dlq"
	}
	config.DeadLetterTopic = value

	value, _ = lookup("KAFKA_GROUP_ID")
	value = strings.TrimSpace(value)
	if value == "" {
		value = "message-service"
	}
	config.ConsumerGroup = value

	if len(missingError.Names) != 0 {
		return Config{}, fmt.Errorf("%w", &missingError)
	}
	return config, nil
}

var ErrInvalid = errors.New("invalid value")

type MissingError struct{ Names []string }

func (e *MissingError) Error() string {
	return strings.Join(e.Names, ", ")
}
