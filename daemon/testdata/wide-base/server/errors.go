package server

import (
	"errors"
	"net/http"

	"example.com/shipdesk/store"
)

// The codes an error answer carries (docs/errors.md).
const (
	codeInvalid  = "invalid_request"
	codeNotFound = "not_found"
	codeConflict = "conflict"
	codeRefunded = "already_refunded"
	codeInternal = "internal"
)

// httpStatus is each code's HTTP status.
var httpStatus = map[string]int{
	codeInvalid:    http.StatusBadRequest,
	"unauthorized": http.StatusUnauthorized,
	codeNotFound:   http.StatusNotFound,
	codeConflict:   http.StatusConflict,
	codeRefunded:   http.StatusConflict,
	"rate_limited": http.StatusTooManyRequests,
	codeInternal:   http.StatusInternalServerError,
	"unavailable":  http.StatusServiceUnavailable,
	"timeout":      http.StatusGatewayTimeout,
	"store_busy":   http.StatusServiceUnavailable,
}

// sayRetry is the codes an answer calls retryable.
var sayRetry = map[string]bool{"rate_limited": true, "unavailable": true, "timeout": true, "store_busy": true}

type errorBody struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// writeError answers with an error.
func writeError(w http.ResponseWriter, code, message string) {
	status, ok := httpStatus[code]
	if !ok {
		status = http.StatusInternalServerError
	}
	writeJSON(w, status, map[string]any{"error": errorBody{Code: code, Message: message, Retryable: sayRetry[code]}})
}

// writeStoreError answers with the error the store gave.
func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, codeNotFound, "there is no such order")
	case errors.Is(err, store.ErrRefunded):
		writeError(w, codeRefunded, err.Error())
	case errors.Is(err, store.ErrBadMove), errors.Is(err, store.ErrTooMuch):
		writeError(w, codeConflict, err.Error())
	default:
		writeError(w, codeInternal, "something went wrong")
	}
}
