package gateway

import (
	"context"
	"fmt"
	"math"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/server/ratelimit"
	"github.com/coxess/forgecloud/internal/server/servers"
	"github.com/coxess/forgecloud/internal/shared/secret"
	"github.com/coxess/forgecloud/internal/shared/version"
)

type enrollmentService struct {
	agentv1.UnimplementedEnrollmentServiceServer
	g *Gateway
}

// Enroll exchanges a one time token and a certificate request for an identity.
func (s *enrollmentService) Enroll(ctx context.Context, req *agentv1.EnrollRequest) (*agentv1.EnrollResponse, error) {
	g := s.g
	if ok, wait := g.enrolments.Allow(ratelimit.IPKey(peerIP(ctx))); !ok {
		return nil, status.Errorf(codes.ResourceExhausted, "too many enrolment attempts, try again in %d s", retryAfter(wait))
	}
	// Refused before the token is used, so that it survives an upgrade.
	if err := checkProtocol(req.GetAgent()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	credential, err := g.servers.Enroll(ctx, secret.New(req.GetToken()), req.GetCsrDer(), agentInfo(req.GetAgent()))
	if err != nil {
		return nil, g.statusOf(ctx, "enrol", err)
	}
	return &agentv1.EnrollResponse{
		ServerId:       credential.ServerID.String(),
		CertificateDer: credential.CertificateDER,
		CaBundleDer:    credential.CABundleDER,
		NotAfter:       timestamppb.New(credential.Certificate.NotAfter),
	}, nil
}

// checkProtocol refuses another major version with a clear error.
func checkProtocol(info *agentv1.AgentInfo) error {
	if major := info.GetProtocolMajor(); major != version.ProtocolMajor {
		return status.Error(codes.FailedPrecondition,
			fmt.Sprintf("agent protocol %d.%d is not supported, this control plane speaks %d.%d",
				major, info.GetProtocolMinor(), version.ProtocolMajor, version.ProtocolMinor))
	}
	return nil
}

func agentInfo(info *agentv1.AgentInfo) servers.AgentInfo {
	return servers.AgentInfo{
		Version: info.GetAgentVersion(),
		Host: servers.HostInfo{
			Hostname:      info.GetHostname(),
			OS:            info.GetOs(),
			Arch:          info.GetArch(),
			Kernel:        info.GetKernel(),
			DockerVersion: info.GetDockerVersion(),
			CPUCount:      info.GetCpuCount(),
			ProtocolMajor: info.GetProtocolMajor(),
			ProtocolMinor: info.GetProtocolMinor(),
		},
	}
}

// retryAfter formats a wait in whole seconds.
func retryAfter(wait time.Duration) int { return int(math.Ceil(wait.Seconds())) }
