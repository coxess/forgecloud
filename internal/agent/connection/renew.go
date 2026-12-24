package connection

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"slices"

	agentv1 "github.com/coxess/forgecloud/internal/gen/agentv1"
	"github.com/coxess/forgecloud/internal/shared/pki"
)

func (c *Client) renewalDue() bool {
	return pki.NeedsRenewal(c.identity.Load().Certificate, c.o.Now())
}

// renew replaces the certificate, using the current one and a new key. The
// current identity stays in use until the new one is safely stored.
func (c *Client) renew(ctx context.Context, client agentv1.AgentServiceClient) error {
	old := c.identity.Load()
	key, err := pki.GenerateKey()
	if err != nil {
		return fmt.Errorf("generate private key: %w", err)
	}
	csr, err := pki.NewCSR(key)
	if err != nil {
		return fmt.Errorf("create certificate request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, c.o.Timings.Call)
	defer cancel()
	res, err := client.RenewCertificate(ctx, &agentv1.RenewRequest{CsrDer: csr})
	if err != nil {
		return fmt.Errorf("renew certificate: %w", err)
	}
	id, err := issued(key, res.GetCertificateDer(), res.GetCaBundleDer(), old.ServerID, c.o.Now())
	if err != nil {
		return fmt.Errorf("renewal response: %w", err)
	}
	// A rotation passes through a bundle holding both CAs. A bundle sharing no
	// CA with the current one would cut the agent off if it were wrong.
	known := func(ca *x509.Certificate) bool {
		return slices.ContainsFunc(old.Authorities, ca.Equal)
	}
	if !slices.ContainsFunc(id.Authorities, known) {
		return errors.New("renewal response: the CA bundle shares no certificate with the current one")
	}
	if err := c.o.Store.Save(id); err != nil {
		return err
	}
	c.identity.Store(id)
	c.o.Logger.Info("certificate renewed", "not_after", id.Certificate.NotAfter)
	return nil
}
