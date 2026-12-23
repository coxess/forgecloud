// Package dockerx is the only package that imports the Moby client, so that
// changes in its pre-1.0 API stay local. This version needs only liveness and
// the server version.
package dockerx

import (
	"context"
	"fmt"

	"github.com/moby/moby/client"

	"github.com/coxess/forgecloud/internal/shared/version"
)

// DefaultSocket is the local Docker socket. The agent never uses TCP and
// ignores DOCKER_HOST.
const DefaultSocket = "/var/run/docker.sock"

// Client talks to the local Docker Engine.
type Client struct{ api *client.Client }

// New returns a client for the Unix socket. It does not connect until used, so
// the agent can start while Docker is down.
func New(socket string) (*Client, error) {
	api, err := client.New(
		client.WithHost("unix://"+socket),
		client.WithUserAgent("forgecloud-agent/"+version.Version),
	)
	if err != nil {
		return nil, fmt.Errorf("create docker client: %w", err)
	}
	return &Client{api: api}, nil
}

// Ping reports whether the Docker Engine answers.
func (c *Client) Ping(ctx context.Context) error {
	if _, err := c.api.Ping(ctx, client.PingOptions{}); err != nil {
		return fmt.Errorf("ping docker: %w", err)
	}
	return nil
}

// ServerVersion returns the Docker Engine version, for example "29.1.2".
func (c *Client) ServerVersion(ctx context.Context) (string, error) {
	res, err := c.api.ServerVersion(ctx, client.ServerVersionOptions{})
	if err != nil {
		return "", fmt.Errorf("docker server version: %w", err)
	}
	return res.Version, nil
}

// Close releases idle connections.
func (c *Client) Close() error { return c.api.Close() }
