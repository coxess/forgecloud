package gateway

import (
	"context"
	"errors"
	"log/slog"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/coxess/forgecloud/internal/server/apperr"
)

// statusOf maps an error to the codes of the agent protocol, in this one place.
// See the status code table in docs/02-architecture/agent-protocol.md.
func (g *Gateway) statusOf(ctx context.Context, operation string, err error) error {
	if _, ok := status.FromError(err); ok {
		return err
	}
	var domain *apperr.Error
	if errors.As(err, &domain) {
		switch domain.Code {
		case apperr.EnrollmentRefused:
			return status.Error(codes.PermissionDenied, domain.Message)
		case apperr.ServerRevoked:
			return status.Error(codes.Unauthenticated, domain.Message)
		case apperr.UnsupportedProtocol:
			return status.Error(codes.FailedPrecondition, domain.Message)
		case apperr.ValidationFailed:
			return status.Error(codes.InvalidArgument, domain.Error())
		case apperr.RateLimited:
			return status.Error(codes.ResourceExhausted, domain.Message)
		}
	}
	if errors.Is(err, context.Canceled) && ctx.Err() != nil {
		return status.FromContextError(ctx.Err()).Err()
	}
	// Anything else is a fault of the Control Plane or its database, after which
	// the agent reconnects with backoff. Details stay in the log.
	g.log.ErrorContext(ctx, "agent request failed", slog.String("operation", operation), slog.Any("error", err))
	return status.Error(codes.Unavailable, "the control plane is temporarily unavailable")
}
