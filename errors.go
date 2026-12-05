package gptmail

import (
	"errors"
	"fmt"
	"time"
)

// Sentinel errors. Match them with errors.Is.
var (
	// ErrAccessDenied means the mailbox was refused: private domain or rejected token.
	ErrAccessDenied = errors.New("gptmail: access denied")
	// ErrRateLimited means the site answered HTTP 429.
	ErrRateLimited = errors.New("gptmail: rate limited")
	// ErrVerificationRequired means the site demanded a browser challenge
	// (Turnstile) that plain HTTP cannot pass.
	ErrVerificationRequired = errors.New("gptmail: browser verification required")
	// ErrWaitTimeout means no matching message arrived before the timeout.
	ErrWaitTimeout = errors.New("gptmail: timed out waiting for a message")
	// ErrUnsupportedDomain means the requested domain is not offered by the site.
	ErrUnsupportedDomain = errors.New("gptmail: unsupported domain")
	// ErrInvalidAddress means the local part or address is malformed.
	ErrInvalidAddress = errors.New("gptmail: invalid address")
)

// APIError is an error reported by the site. Use errors.As to inspect it and
// errors.Is to match it against the sentinel errors above.
type APIError struct {
	// Status is the HTTP status code of the response.
	Status int
	// Message is the error text returned by the site.
	Message string
	// RetryAfter is the delay suggested by the site on HTTP 429, if any.
	RetryAfter time.Duration
	// Body is the raw response body.
	Body []byte

	kind error
}

func (e *APIError) Error() string {
	return fmt.Sprintf("gptmail: %s (HTTP %d)", e.Message, e.Status)
}

// Unwrap exposes the sentinel error this APIError corresponds to, if any.
func (e *APIError) Unwrap() error { return e.kind }
