package replay

import "errors"

var ErrCaughtUp = errors.New("caught up with the dead-letter topic")
