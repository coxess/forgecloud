package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3filter"
	nethttpmiddleware "github.com/oapi-codegen/nethttp-middleware"

	"github.com/coxess/forgecloud/internal/gen/apiv1"
	"github.com/coxess/forgecloud/internal/server/apperr"
)

// statusByCode is the one place where domain codes become HTTP statuses, as
// listed in docs/04-api/api-overview.md. Other codes are internal errors.
var statusByCode = map[apperr.Code]int{
	apperr.MalformedRequest:   http.StatusBadRequest,
	apperr.InvalidCursor:      http.StatusBadRequest,
	apperr.Unauthenticated:    http.StatusUnauthorized,
	apperr.InvalidCredentials: http.StatusUnauthorized,
	apperr.Forbidden:          http.StatusForbidden,
	apperr.CrossOriginRequest: http.StatusForbidden,
	apperr.NotFound:           http.StatusNotFound,
	apperr.AlreadyExists:      http.StatusConflict,
	apperr.ResourceInUse:      http.StatusConflict,
	apperr.ValidationFailed:   http.StatusUnprocessableEntity,
	apperr.RateLimited:        http.StatusTooManyRequests,
	apperr.ServiceUnavailable: http.StatusServiceUnavailable,

	apperr.OperationInProgress: http.StatusConflict,
	apperr.NotCancellable:      http.StatusConflict,
	apperr.NoActiveDeployment:  http.StatusConflict,
	apperr.ImageNotAvailable:   http.StatusConflict,
	apperr.IdempotencyMismatch: http.StatusConflict,
}

// rateLimited is a refusal that says when to try again.
type rateLimited struct{ wait time.Duration }

func (e rateLimited) Error() string { return "rate limited" }

// writeError answers with the problem form of err. Errors that are not domain
// errors are logged here and nowhere else, and their text is not sent.
func (a *api) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var limited rateLimited
	if errors.As(err, &limited) {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(limited.wait.Seconds())))))
		a.writeProblem(w, r, apperr.RateLimited, "Too many requests. Try again later.", nil)
		return
	}
	var domain *apperr.Error
	if errors.As(err, &domain) {
		if _, ok := statusByCode[domain.Code]; ok {
			a.writeProblem(w, r, domain.Code, domain.Message, domain.Fields)
			return
		}
	}
	if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
		// The client has gone, so nobody reads the answer.
		a.writeProblem(w, r, apperr.ServiceUnavailable, "The request was cancelled.", nil)
		return
	}
	a.log.ErrorContext(r.Context(), "request failed",
		slog.String("request_id", stateFrom(r.Context()).id), slog.Any("error", err))
	var network net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network) {
		a.writeProblem(w, r, apperr.ServiceUnavailable, "The service is temporarily unavailable.", nil)
		return
	}
	a.writeProblem(w, r, apperr.Internal, "", nil)
}

// writeProblem sends an RFC 9457 problem.
func (a *api) writeProblem(w http.ResponseWriter, r *http.Request, code apperr.Code, detail string, fields []apperr.FieldError) {
	status, ok := statusByCode[code]
	if !ok {
		status, code, detail = http.StatusInternalServerError, apperr.Internal, "An internal error occurred."
	}
	problem := apiv1.Problem{
		Type:   "about:blank",
		Title:  http.StatusText(status),
		Status: status,
		Code:   string(code),
	}
	if detail != "" {
		problem.Detail = &detail
	}
	if id := stateFrom(r.Context()).id; id != "" {
		problem.RequestId = &id
	}
	if len(fields) > 0 {
		list := make([]apiv1.FieldError, len(fields))
		for i, f := range fields {
			list[i] = apiv1.FieldError{Field: f.Field, Code: f.Code, Message: f.Message}
		}
		problem.Errors = &list
	}
	writeProblemJSON(w, status, problem)
}

func writeProblemJSON(w http.ResponseWriter, status int, problem apiv1.Problem) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problem)
}

// badParameter answers parameters the generated code cannot parse. A path that
// holds no ID names nothing.
func (a *api) badParameter(w http.ResponseWriter, r *http.Request, err error) {
	var format *apiv1.InvalidParamFormatError
	if errors.As(err, &format) && strings.HasSuffix(format.ParamName, "Id") {
		a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
		return
	}
	name := ""
	if errors.As(err, &format) {
		name = format.ParamName
	}
	a.writeError(w, r, apperr.InvalidField(name, "invalid_value", "The value cannot be read."))
}

// validationFailed answers requests that do not match the OpenAPI document:
// unreadable bodies are malformed_request, values that break a rule are
// validation_failed.
func (a *api) validationFailed(_ context.Context, err error, w http.ResponseWriter, r *http.Request, opts nethttpmiddleware.ErrorHandlerOpts) {
	if opts.MatchedRoute == nil {
		a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
		return
	}
	var fields []apperr.FieldError
	for _, e := range flatten(err) {
		var request *openapi3filter.RequestError
		if !errors.As(e, &request) {
			a.writeError(w, r, fmt.Errorf("validate request: %w", e))
			return
		}
		if p := request.Parameter; p != nil {
			if p.In == openapi3.ParameterInPath {
				a.writeProblem(w, r, apperr.NotFound, "Not found.", nil)
				return
			}
			fields = append(fields, parameterErrors(p.Name, request.Err)...)
			continue
		}
		var tooLarge *http.MaxBytesError
		var parse *openapi3filter.ParseError
		switch {
		case errors.As(request.Err, &tooLarge):
			a.writeProblem(w, r, apperr.MalformedRequest, "The request body is larger than 1 MiB.", nil)
			return
		case errors.Is(request.Err, openapi3filter.ErrInvalidRequired):
			a.writeProblem(w, r, apperr.MalformedRequest, "A request body is required.", nil)
			return
		case errors.As(request.Err, &parse):
			a.writeProblem(w, r, apperr.MalformedRequest, "The request body is not valid JSON.", nil)
			return
		case request.Err == nil:
			a.writeProblem(w, r, apperr.MalformedRequest, "Send the body as application/json.", nil)
			return
		}
		schemaFields := schemaErrors(request.Err)
		if len(schemaFields) == 0 {
			a.writeProblem(w, r, apperr.MalformedRequest, "The request cannot be read.", nil)
			return
		}
		fields = append(fields, schemaFields...)
	}
	slices.SortStableFunc(fields, func(x, y apperr.FieldError) int { return strings.Compare(x.Field, y.Field) })
	a.writeError(w, r, apperr.Invalid(fields...))
}

// flatten splits nested multi errors.
func flatten(err error) []error {
	if multi, ok := err.(openapi3.MultiError); ok {
		var all []error
		for _, e := range multi {
			all = append(all, flatten(e)...)
		}
		return all
	}
	return []error{err}
}

var unsupportedProperty = regexp.MustCompile(`^property "(.*)" is unsupported$`)

// schemaErrors names the fields that broke a schema rule. Reasons never quote
// the submitted values, so they are safe to return.
func schemaErrors(err error) []apperr.FieldError {
	var fields []apperr.FieldError
	for _, e := range flatten(err) {
		var schema *openapi3.SchemaError
		if !errors.As(e, &schema) {
			continue
		}
		path := schema.JSONPointer()
		field := apperr.FieldError{Field: strings.Join(path, "."), Code: codeOfSchemaRule(schema.SchemaField), Message: schema.Reason}
		if m := unsupportedProperty.FindStringSubmatch(schema.Reason); m != nil {
			field = apperr.FieldError{Field: strings.Join(append(path, m[1]), "."), Code: "unknown_field", Message: "This field is not accepted."}
		}
		if field.Field == "" {
			field.Field = "body"
		}
		fields = append(fields, field)
	}
	return fields
}

func parameterErrors(name string, err error) []apperr.FieldError {
	fields := schemaErrors(err)
	if len(fields) == 0 {
		return []apperr.FieldError{{Field: name, Code: "invalid_value", Message: "The value cannot be read."}}
	}
	for i := range fields {
		fields[i].Field = name
	}
	return fields
}

func codeOfSchemaRule(rule string) string {
	switch rule {
	case "required":
		return "required"
	case "minLength":
		return "too_short"
	case "maxLength":
		return "too_long"
	case "minimum":
		return "too_small"
	case "maximum":
		return "too_large"
	case "type", "nullable":
		return "invalid_type"
	case "format", "pattern":
		return "invalid_format"
	default:
		return "invalid_value"
	}
}
