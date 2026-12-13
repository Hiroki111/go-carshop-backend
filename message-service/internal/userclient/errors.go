package userclient

import "errors"

var ErrUserNotFound = errors.New("user not found")

var ErrRejected = errors.New("user-service rejected the request")
