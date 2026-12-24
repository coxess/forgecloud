package connection

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/protobuf/proto"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/pki"
	"github.com/coxess/forgecloud/internal/shared/version"
)

// maxMessage is the message size limit of the protocol.
const maxMessage = 4 << 20

// agentInfo copies info and states the protocol this package speaks, which the
// Control Plane requires in EnrollRequest and Hello.
func agentInfo(info *agentv1.AgentInfo) *agentv1.AgentInfo {
	out := &agentv1.AgentInfo{}
	if info != nil {
		out = proto.Clone(info).(*agentv1.AgentInfo)
	}
	out.ProtocolMajor = version.ProtocolMajor
	out.ProtocolMinor = version.ProtocolMinor
	if out.AgentVersion == "" {
		out.AgentVersion = version.Version
	}
	return out
}

// ServerHost returns the host part of a host:port Control Plane address.
func ServerHost(server string) (string, error) {
	host, port, err := net.SplitHostPort(server)
	if err == nil {
		if n, perr := strconv.ParseUint(port, 10, 16); perr != nil || n == 0 {
			err = errors.New("invalid port")
		}
	}
	if err != nil || host == "" || strings.ContainsAny(host, " \t\r\n/\\@?#") {
		return "", fmt.Errorf("server address %q must be host:port", server)
	}
	return host, nil
}

// pinnedTLS is used once, at enrolment, when there is no trust store yet. The
// server is accepted only if its chain ends in the pinned CA and its
// certificate is valid for host. The system trust store plays no part.
func pinnedTLS(host, pin string, now func() time.Time) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: host,
		Time:       now,
		// Replaced by VerifyConnection, which runs on every handshake, before
		// anything is sent to the server.
		InsecureSkipVerify: true,
		VerifyConnection: func(state tls.ConnectionState) error {
			raw := make([][]byte, len(state.PeerCertificates))
			for i, c := range state.PeerCertificates {
				raw[i] = c.Raw
			}
			_, err := pki.VerifyPinnedChain(raw, pin, host, now())
			return err
		},
	}
}

// identityTLS trusts only the stored CA and presents the client certificate.
func identityTLS(host string, id *Identity, now func() time.Time) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ServerName: host,
		Time:       now,
		RootCAs:    id.pool(),
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			return id.tlsCertificate(), nil
		},
	}
}

// dial prepares a connection. Nothing is sent until the first call. A zero
// keepalive leaves gRPC's default, which sends no pings.
func dial(server string, tlsConfig *tls.Config, ping keepalive.ClientParameters) (*grpc.ClientConn, error) {
	options := []grpc.DialOption{
		grpc.WithTransportCredentials(credentials.NewTLS(tlsConfig)),
		grpc.WithUserAgent("forgecloud-agent/" + version.Version),
		grpc.WithDefaultCallOptions(grpc.MaxCallRecvMsgSize(maxMessage), grpc.MaxCallSendMsgSize(maxMessage)),
	}
	if ping.Time > 0 {
		options = append(options, grpc.WithKeepaliveParams(ping))
	}
	return grpc.NewClient("dns:///"+server, options...)
}
