package consumer_test

import (
	"math"
	"testing"
	"time"

	"github.com/Hiroki111/go-carshop-backend/message-service/internal/consumer"
	"github.com/stretchr/testify/require"
)

// delays asks the policy for the delay of each attempt, in the order given.
func delays(backoff func(attempt int) time.Duration, attempts ...int) []time.Duration {
	got := make([]time.Duration, len(attempts))
	for i, attempt := range attempts {
		got[i] = backoff(attempt)
	}
	return got
}

func TestExponentialBackoff_DoublesTheDelayOnEveryAttempt(t *testing.T) {
	backoff := consumer.ExponentialBackoff(5*time.Second, time.Minute)

	require.Equal(t,
		[]time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second},
		delays(backoff, 0, 1, 2, 3))
}

func TestExponentialBackoff_NeverExceedsTheMaximum(t *testing.T) {
	backoff := consumer.ExponentialBackoff(5*time.Second, time.Minute)

	// 80 seconds would be next after 40.
	require.Equal(t,
		[]time.Duration{time.Minute, time.Minute, time.Minute, time.Minute},
		delays(backoff, 4, 5, 6, 10))
}

// Doubling a Duration over and over wraps around at some point, and a wrapped
// delay is zero or negative: the consumer would retry in a tight loop exactly
// when the outage is the longest.
func TestExponentialBackoff_ALongRunOfFailuresStaysAtTheMaximum(t *testing.T) {
	backoff := consumer.ExponentialBackoff(5*time.Second, time.Minute)

	require.Equal(t,
		[]time.Duration{time.Minute, time.Minute, time.Minute, time.Minute, time.Minute, time.Minute},
		delays(backoff, 62, 63, 64, 100, 10000, math.MaxInt))
}

// A maximum below the initial delay is a mistake in the settings. The delay
// never drops under the initial one: that is the delay somebody asked for, and
// the maximum only limits how far it grows.
func TestExponentialBackoff_AMaximumBelowTheInitialDelayMeansNoGrowth(t *testing.T) {
	tests := []struct {
		name string
		max  time.Duration
	}{
		{name: "lower than the initial delay", max: time.Second},
		{name: "zero", max: 0},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backoff := consumer.ExponentialBackoff(5*time.Second, test.max)

			require.Equal(t,
				[]time.Duration{5 * time.Second, 5 * time.Second, 5 * time.Second, 5 * time.Second},
				delays(backoff, 0, 1, 2, 10))
		})
	}
}

func TestExponentialBackoff_NegativeDelay(t *testing.T) {
	backoff := consumer.ExponentialBackoff(-1*time.Second, math.MaxInt64)

	require.Equal(t,
		[]time.Duration{0, 0, 0},
		delays(backoff, 0, 1, 2))
}

func TestExponentialBackoff_ZeroDelay(t *testing.T) {
	backoff := consumer.ExponentialBackoff(0, math.MaxInt64)

	require.Equal(t,
		[]time.Duration{0, 0, 0},
		delays(backoff, 0, 1, 2))
}

// With a maximum close to the largest Duration, the doubling itself can run past
// it before the cap is looked at, and a wrapped delay is zero or negative. Here
// the maximum is far above anything that could be reached by doubling slowly,
// so it is the number of attempts that gets the delay there.
func TestExponentialBackoff_AHugeMaximumDoesNotOverflow(t *testing.T) {
	backoff := consumer.ExponentialBackoff(5*time.Second, math.MaxInt64)

	require.Equal(t,
		[]time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second},
		delays(backoff, 0, 1, 2))
	require.Equal(t,
		[]time.Duration{math.MaxInt64, math.MaxInt64, math.MaxInt64},
		delays(backoff, 62, 100, 1000))
}
