package config

import (
	"fmt"
	"strings"
)

type ReplayConfig struct {
	KafkaBrokers    []string
	OrdersTopic     string
	DeadLetterTopic string
	ReplayGroup     string
}

func LoadReplay(lookup func(string) (string, bool)) (ReplayConfig, error) {
	var cfg ReplayConfig
	var missingError MissingError

	val, _ := lookup("KAFKA_BROKERS")
	for _, broker := range strings.Split(val, ",") {
		trimmedBroker := strings.TrimSpace(broker)
		if trimmedBroker != "" {
			cfg.KafkaBrokers = append(cfg.KafkaBrokers, trimmedBroker)
		}
	}

	if len(cfg.KafkaBrokers) == 0 {
		missingError.Names = append(missingError.Names, "KAFKA_BROKERS")
	}

	settings := []setting{
		{
			key:      "KAFKA_TOPIC",
			dest:     &cfg.OrdersTopic,
			fallback: "orders",
		},
		{
			key:      "KAFKA_DLQ_TOPIC",
			dest:     &cfg.DeadLetterTopic,
			fallback: "orders.dlq",
		},
		{
			key:      "KAFKA_REPLAY_GROUP_ID",
			dest:     &cfg.ReplayGroup,
			fallback: "message-service-replay",
		},
	}

	for _, s := range settings {
		val, _ := lookup(s.key)
		val = strings.TrimSpace(val)
		if val == "" {
			val = s.fallback
		}
		*s.dest = val
	}

	if len(missingError.Names) > 0 {
		return ReplayConfig{}, &missingError
	}

	if cfg.OrdersTopic == cfg.DeadLetterTopic {
		return ReplayConfig{}, fmt.Errorf("orders topic and dead letter topic must not be the same : %w", ErrInvalid)
	}

	return cfg, nil
}
