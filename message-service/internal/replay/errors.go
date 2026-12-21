package replay

import "errors"

var ErrCaughtUp = errors.New("All records in the source have been caught up.")
