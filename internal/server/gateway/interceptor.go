package gateway

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/audit"
	"github.com/coxess/forgecloud/internal/server/ca"
	"github.com/coxess/forgecloud/internal/shared/pki"
)

// agentIdentity is taken from the verified client certificate of a call.
type agentIdentity struct {
	serverID uuid.UUID
	serial   string
	notAfter time.Time
}

type identityKey struct{}

func identityFrom(ctx context.Context) (agentIdentity, bool) {
	id, ok := ctx.Value(identityKey{}).(agentIdentity)
	return id, ok
}

// admit applies the transport rules before any handler runs: only enrolment
// works without a valid client certificate.
func (g *Gateway) admit(ctx context.Context, method string) (context.Context, error) {
	ctx = audit.WithRequest(ctx, audit.RequestInfo{ID: "rpc_" + strings.ToLower(rand.Text()[:12]), IP: peerIP(ctx)})
	if method == agentv1.EnrollmentService_Enroll_FullMethodName {
		return ctx, nil
	}
	id, err := g.identify(ctx)
	if err != nil {
		g.log.DebugContext(ctx, "agent call without a valid certificate", slog.String("method", method), slog.Any("error", err))
		return nil, status.Error(codes.Unauthenticated, "a valid client certificate is required")
	}
	if err := g.authenticate(ctx, id); err != nil {
		return nil, g.statusOf(ctx, "authenticate agent", err)
	}
	return context.WithValue(ctx, identityKey{}, id), nil
}

// identify reads the identity from the certificate that TLS verified.
func (g *Gateway) identify(ctx context.Context) (agentIdentity, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return agentIdentity{}, errors.New("no peer information")
	}
	info, ok := p.AuthInfo.(credentials.TLSInfo)
	if !ok || len(info.State.VerifiedChains) == 0 {
		return agentIdentity{}, errors.New("no verified client certificate")
	}
	leaf := info.State.VerifiedChains[0][0]
	// The handshake checked this once. A long lived connection outlives it.
	if g.now().After(leaf.NotAfter) {
		return agentIdentity{}, errors.New("the client certificate has expired")
	}
	name, err := pki.ServerIDFromCertificate(leaf)
	if err != nil {
		return agentIdentity{}, err
	}
	serverID, err := uuid.Parse(name)
	if err != nil {
		return agentIdentity{}, fmt.Errorf("server ID in certificate: %w", err)
	}
	return agentIdentity{serverID: serverID, serial: ca.Serial(leaf), notAfter: leaf.NotAfter}, nil
}

// authenticate checks the serial number and server state.
func (g *Gateway) authenticate(ctx context.Context, id agentIdentity) error {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	return g.servers.Authenticate(ctx, id.serverID, id.serial)
}

func (g *Gateway) unaryInterceptor(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
	defer g.recoverPanic(ctx, info.FullMethod, &err)
	ctx, err = g.admit(ctx, info.FullMethod)
	if err != nil {
		return nil, err
	}
	return handler(ctx, req)
}

func (g *Gateway) streamInterceptor(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
	defer g.recoverPanic(ss.Context(), info.FullMethod, &err)
	ctx, err := g.admit(ss.Context(), info.FullMethod)
	if err != nil {
		return err
	}
	return handler(srv, &identifiedStream{ServerStream: ss, ctx: ctx})
}

// identifiedStream carries the identity to stream handlers.
type identifiedStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *identifiedStream) Context() context.Context { return s.ctx }

// recoverPanic turns a bug in one call into an error instead of a crash.
func (g *Gateway) recoverPanic(ctx context.Context, method string, err *error) {
	if v := recover(); v != nil {
		g.log.ErrorContext(ctx, "panic in agent call", slog.String("method", method),
			slog.Any("panic", v), slog.String("stack", string(debug.Stack())))
		*err = status.Error(codes.Internal, "internal error")
	}
}

// peerIP is the address of the connection. Port 7443 is not behind a proxy.
func peerIP(ctx context.Context) netip.Addr {
	p, ok := peer.FromContext(ctx)
	if !ok || p.Addr == nil {
		return netip.Addr{}
	}
	addr, err := netip.ParseAddrPort(p.Addr.String())
	if err != nil {
		return netip.Addr{}
	}
	return addr.Addr().Unmap()
}
