package regclient

import (
	"errors"
	"time"
)

// Kind classifies a registry failure.
type Kind string

const (
	KindAuth        Kind = "auth"
	KindNotFound    Kind = "not_found"
	KindRateLimited Kind = "rate_limited"
	KindNetwork     Kind = "network"
	KindProtocol    Kind = "protocol"
)

// Error is the error type returned by Client. Msg never holds a credential or
// token. RetryAfter is set for KindRateLimited: how long to leave the registry
// alone.
type Error struct {
	Kind       Kind
	Msg        string
	RetryAfter time.Duration
}

// Error returns Msg.
func (e *Error) Error() string { return e.Msg }

var errNotImplemented = errors.New("regclient: not implemented")
