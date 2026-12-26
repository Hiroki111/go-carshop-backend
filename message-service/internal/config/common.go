package config

import (
	"errors"
	"fmt"
	"strings"
)

var ErrInvalid = errors.New("invalid value")

type setting struct {
	key      string
	dest     *string
	fallback string
	required bool
}

type MissingError struct {
	Names []string
}

func (e *MissingError) Error() string {
	return fmt.Sprintf("missing settings: %s", strings.Join(e.Names, ", "))
}

func parseBrokers(value string) []string {
	brokers := make([]string, 0)
	for _, broker := range strings.Split(value, ",") {
		broker = strings.TrimSpace(broker)
		if broker != "" {
			brokers = append(brokers, broker)
		}
	}
	return brokers
}
