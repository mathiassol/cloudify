// Package api holds HTTP helpers shared by all modules: JSON responses,
// typed errors, and request decoding.
package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
)

// ErrorBody is the wire format of every error.
type ErrorBody struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail carries a stable machine code and human message.
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// Details is optional structured context (e.g. the conflicting DNS records).
	Details any `json:"details,omitempty"`
}

// Err is a typed API error that handlers can return.
type Err struct {
	Status  int
	Code    string
	Message string
	Details any
}

// WithDetails returns a copy of e carrying structured details.
func (e *Err) WithDetails(d any) *Err {
	c := *e
	c.Details = d
	return &c
}

func (e *Err) Error() string { return e.Code + ": " + e.Message }

// E constructs an API error.
func E(status int, code, format string, args ...any) *Err {
	return &Err{Status: status, Code: code, Message: fmt.Sprintf(format, args...)}
}

// Common errors.
var (
	ErrUnauthorized = E(http.StatusUnauthorized, "unauthorized", "authentication required")
	ErrForbidden    = E(http.StatusForbidden, "forbidden", "you do not have permission for this action")
	ErrNotFound     = E(http.StatusNotFound, "not_found", "resource not found")
)

// JSON writes v with status.
func JSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

// OK writes 200 with v.
func OK(w http.ResponseWriter, v any) { JSON(w, http.StatusOK, v) }

// Error writes an error body.
func Error(w http.ResponseWriter, status int, code, msg string) {
	JSON(w, status, ErrorBody{Error: ErrorDetail{Code: code, Message: msg}})
}

// Fail writes err, mapping *Err to its status and anything else to 500.
func Fail(w http.ResponseWriter, err error) {
	var e *Err
	if errors.As(err, &e) {
		JSON(w, e.Status, ErrorBody{Error: ErrorDetail{Code: e.Code, Message: e.Message, Details: e.Details}})
		return
	}
	Error(w, http.StatusInternalServerError, "internal", err.Error())
}

// MaxBody is the default request body limit.
const MaxBody = 1 << 20

// Decode reads a JSON body into v, rejecting unknown fields.
//
// The body stays readable afterwards, so a handler may still forward the
// request to another server.
func Decode(r *http.Request, v any) error {
	b, err := io.ReadAll(io.LimitReader(r.Body, MaxBody))
	r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(b))
	r.ContentLength = int64(len(b))
	if err != nil {
		return E(http.StatusBadRequest, "bad_request", "reading body: %v", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return E(http.StatusBadRequest, "bad_request", "invalid JSON body: %v", err)
	}
	return nil
}

// Handler adapts a function returning error into an http.HandlerFunc.
func Handler(fn func(w http.ResponseWriter, r *http.Request) error) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := fn(w, r); err != nil {
			Fail(w, err)
		}
	}
}

var nameRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// ValidName checks DNS-label style names (pods, roles, endpoints).
func ValidName(s string) bool { return nameRe.MatchString(s) }

// BadRequest is shorthand for a 400 error.
func BadRequest(format string, args ...any) *Err {
	return E(http.StatusBadRequest, "bad_request", format, args...)
}

// Conflict is shorthand for a 409 error.
func Conflict(format string, args ...any) *Err {
	return E(http.StatusConflict, "conflict", format, args...)
}

// Bearer extracts a bearer token from the Authorization header.
func Bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
