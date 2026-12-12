package reactagent

import (
	"errors"
	"strings"
)

// ErrContextOverflow marks an upstream rejection because the request exceeded the model's context
// window. Errors returned by streamers match it with errors.Is while still wrapping the host error.
var ErrContextOverflow = errors.New("reactagent: request exceeds the model context window")

type contextOverflowError struct{ err error }

func (e *contextOverflowError) Error() string   { return e.err.Error() }
func (e *contextOverflowError) Unwrap() []error { return []error{ErrContextOverflow, e.err} }

var contextOverflowHints = []string{
	"context_length_exceeded", "context length", "maximum context", "context window",
	"too many tokens", "prompt is too long", "input is too long", "reduce the length",
	"maximum input length", "exceeds the model", "request too large", "string_above_max_length",
}

// markContextOverflow wraps err with ErrContextOverflow when the upstream response says the
// prompt did not fit (HTTP 400/413 with a context-length message).
func markContextOverflow(status int, body []byte, err error) error {
	if err == nil || (status != 400 && status != 413) {
		return err
	}
	lower := strings.ToLower(string(body))
	for _, h := range contextOverflowHints {
		if strings.Contains(lower, h) {
			return &contextOverflowError{err: err}
		}
	}
	return err
}
