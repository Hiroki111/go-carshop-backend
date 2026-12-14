package consumer

import "time"

func ExponentialBackoff(initial, max time.Duration) func(attempt int) time.Duration {
	callback := func(attempt int) time.Duration {
		if max < initial {
			return initial
		}

		time := initial
		for time <= max && attempt > 0 {
			time *= 2
			attempt--
		}
		if time > max {
			return max
		}
		return time
	}

	return callback
}
