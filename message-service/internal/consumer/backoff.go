package consumer

import "time"

func ExponentialBackoff(initial, max time.Duration) func(attempt int) time.Duration {
	callback := func(attempt int) time.Duration {
		if initial <= 0 {
			return 0
		}
		if max < initial {
			return initial
		}

		delay := initial
		for attempt > 0 {
			if delay > max/2 {
				return max
			}
			delay *= 2
			attempt--
		}

		return delay
	}

	return callback
}
