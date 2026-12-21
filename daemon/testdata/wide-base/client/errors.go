package client

import (
	"encoding/json"
	"fmt"
)

// Error is an error answer from the API (docs/errors.md).
type Error struct {
	HTTPStatus int
	Code       string
	Message    string
}

func (e *Error) Error() string {
	return fmt.Sprintf("shipdesk: %s (%s)", e.Message, e.Code)
}

// networkError is a request that got no answer.
type networkError struct{ err error }

func (e *networkError) Error() string { return "shipdesk: no answer: " + e.err.Error() }
func (e *networkError) Unwrap() error { return e.err }

// readError reads an error answer. One that is not the API's own -- a proxy's
// page, say -- gets a code from its HTTP status.
func readError(status int, body []byte) error {
	var answer struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &answer); err == nil && answer.Error.Code != "" {
		return &Error{HTTPStatus: status, Code: answer.Error.Code, Message: answer.Error.Message}
	}
	code := "internal"
	switch status {
	case 429:
		code = "rate_limited"
	case 502, 503:
		code = "unavailable"
	case 504:
		code = "timeout"
	}
	return &Error{HTTPStatus: status, Code: code, Message: fmt.Sprintf("the server answered %d", status)}
}
