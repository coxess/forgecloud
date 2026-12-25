// Package apperr defines the domain errors of the Control Plane. Each carries a
// stable code, which httpapi and the gateway each map to a status in one place.
package apperr

import (
	"errors"
	"fmt"
)

// Code is a stable, client visible error code.
type Code string

// Codes of the HTTP API are listed in docs/04-api/api-overview.md.
const (
	MalformedRequest   Code = "malformed_request"
	InvalidCursor      Code = "invalid_cursor"
	Unauthenticated    Code = "unauthenticated"
	InvalidCredentials Code = "invalid_credentials"
	Forbidden          Code = "forbidden"
	CrossOriginRequest Code = "cross_origin_request"
	NotFound           Code = "not_found"
	AlreadyExists      Code = "already_exists"
	ResourceInUse      Code = "resource_in_use"
	ValidationFailed   Code = "validation_failed"
	RateLimited        Code = "rate_limited"
	ServiceUnavailable Code = "service_unavailable"
	Internal           Code = "internal_error"

	OperationInProgress Code = "operation_in_progress"
	NotCancellable      Code = "not_cancellable"
	NoActiveDeployment  Code = "no_active_deployment"
	ImageNotAvailable   Code = "image_not_available"
	IdempotencyMismatch Code = "idempotency_mismatch"

	// The following are used on the agent protocol only.
	EnrollmentRefused   Code = "enrollment_refused"
	ServerRevoked       Code = "server_revoked"
	UnsupportedProtocol Code = "unsupported_protocol"
)

// FieldError describes one invalid request field.
type FieldError struct {
	Field   string
	Code    string
	Message string
}

// Error is a domain error.
type Error struct {
	Code    Code
	Message string
	Fields  []FieldError
}

// Error implements error.
func (e *Error) Error() string {
	if len(e.Fields) > 0 {
		return fmt.Sprintf("%s: %s (%s: %s)", e.Code, e.Message, e.Fields[0].Field, e.Fields[0].Code)
	}
	return fmt.Sprintf("%s: %s", e.Code, e.Message)
}

// New returns a domain error.
func New(code Code, message string) *Error { return &Error{Code: code, Message: message} }

// Invalid returns a validation_failed error for the given fields.
func Invalid(fields ...FieldError) *Error {
	return &Error{Code: ValidationFailed, Message: "One or more fields are invalid.", Fields: fields}
}

// InvalidField is Invalid with a single field.
func InvalidField(field, code, message string) *Error {
	return Invalid(FieldError{Field: field, Code: code, Message: message})
}

// CodeOf returns the code of a domain error in the chain of err, or Internal.
func CodeOf(err error) Code {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return Internal
}

// Is reports whether err is a domain error with the given code.
func Is(err error, code Code) bool {
	var e *Error
	return errors.As(err, &e) && e.Code == code
}
