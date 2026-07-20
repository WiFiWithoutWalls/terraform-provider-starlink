package client

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
)

// Error is every failure this package produces. Retryable drives the retry
// loop; Status is the HTTP status when one was received (0 for transport
// failures and for envelope rejections that carried no useful status).
type Error struct {
	Message   string
	Status    int
	Retryable bool
	// Envelope holds the human-readable messages lifted out of a
	// ServiceResponse `errors` array, when the failure came from one.
	Envelope []string
	cause    error
}

func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString(e.Message)
	if e.Status != 0 {
		fmt.Fprintf(&b, " (HTTP %d)", e.Status)
	}
	if len(e.Envelope) > 0 {
		b.WriteString(": ")
		b.WriteString(strings.Join(e.Envelope, "; "))
	}
	if e.cause != nil {
		b.WriteString(": ")
		b.WriteString(e.cause.Error())
	}
	return b.String()
}

func (e *Error) Unwrap() error { return e.cause }

// IsRetryable reports whether err is a retryable *Error. Anything that is not
// one of our errors is treated as terminal: we only retry what we classified.
func IsRetryable(err error) bool {
	var e *Error
	if errors.As(err, &e) {
		return e.Retryable
	}
	return false
}

// StatusOf returns the HTTP status carried by err, or 0.
func StatusOf(err error) int {
	var e *Error
	if errors.As(err, &e) {
		return e.Status
	}
	return 0
}

func terminalErr(status int, format string, args ...any) *Error {
	return &Error{Message: fmt.Sprintf(format, args...), Status: status}
}

func retryableErr(status int, format string, args ...any) *Error {
	return &Error{Message: fmt.Sprintf(format, args...), Status: status, Retryable: true}
}

func transportErr(cause error, format string, args ...any) *Error {
	// A transport-level failure never reached the service, so retrying is
	// always safe for the idempotent verbs this client uses.
	return &Error{Message: fmt.Sprintf(format, args...), Retryable: true, cause: cause}
}

// retryableStatus is the classification verified against the live API and
// mirrored from apps/web/lib/errors.ts: throttling and the 5xx family are
// worth another attempt; EVERY other 4xx is a terminal client mistake that a
// retry would only repeat (a bad config body, an unknown router id, a revoked
// credential).
func retryableStatus(status int) bool {
	switch status {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// errorFromStatus builds the right error kind for an HTTP status.
func errorFromStatus(status int, format string, args ...any) *Error {
	if retryableStatus(status) {
		return retryableErr(status, format, args...)
	}
	return terminalErr(status, format, args...)
}
