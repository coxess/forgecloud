package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/coxess/forgecloud/internal/server/secrets"
	"github.com/coxess/forgecloud/internal/shared/config"
	"github.com/coxess/forgecloud/internal/shared/secret"
)

// The variables of docs/06-development/development-environment.md.
const (
	envPublicURL       = "FORGECLOUD_PUBLIC_URL"
	envDatabaseURLFile = "FORGECLOUD_DATABASE_URL_FILE"
	envMasterKeyFile   = "FORGECLOUD_MASTER_KEY_FILE"
	envCADir           = "FORGECLOUD_CA_DIR"
	envHTTPAddr        = "FORGECLOUD_HTTP_ADDR"
	envAgentAddr       = "FORGECLOUD_AGENT_ADDR"
	envMetricsAddr     = "FORGECLOUD_METRICS_ADDR"
	envACMEEmail       = "FORGECLOUD_ACME_EMAIL"
	envLogLevel        = "FORGECLOUD_LOG_LEVEL"
	envDevMode         = "FORGECLOUD_DEV_MODE"
	// envTrustedProxies lists the peers whose X-Forwarded-For is believed.
	envTrustedProxies = "FORGECLOUD_TRUSTED_PROXIES"
	// envInstallDir holds agent.sh and the agent binaries.
	envInstallDir = "FORGECLOUD_INSTALL_DIR"
	// envDNSResolvers lists the DNS servers of the domain checks.
	envDNSResolvers = "FORGECLOUD_DNS_RESOLVERS"
)

const (
	defaultTrustedProxies = "127.0.0.0/8,::1/128"
	defaultInstallDir     = "/usr/local/share/forgecloud/install"
)

// loader collects every configuration problem, so that they are reported
// together.
type loader struct {
	*config.Loader
	errs []error
}

func (a *app) loader() *loader { return &loader{Loader: config.New(a.getenv)} }

func (l *loader) err() error {
	if err := errors.Join(l.Err(), errors.Join(l.errs...)); err != nil {
		return fmt.Errorf("invalid configuration:\n%w", err)
	}
	return nil
}

func (l *loader) invalid(name, format string, args ...any) {
	l.errs = append(l.errs, fmt.Errorf("%s: %s", name, fmt.Sprintf(format, args...)))
}

func (l *loader) logLevel() string {
	v := l.String(envLogLevel, "info")
	var level slog.Level
	if level.UnmarshalText([]byte(v)) != nil {
		l.invalid(envLogLevel, "must be debug, info, warn or error")
	}
	return v
}

func (l *loader) databaseURL() secret.String { return l.SecretFile(envDatabaseURLFile) }

func (l *loader) keyring() *secrets.Keyring {
	value := l.SecretFile(envMasterKeyFile)
	if value.Expose() == "" {
		return nil
	}
	ring, err := secrets.ParseKeyring(value)
	if err != nil {
		l.invalid(envMasterKeyFile, "%v", err)
	}
	return ring
}

// publicURL is the dashboard URL. It must use HTTPS, except that development
// mode allows HTTP on localhost.
func (l *loader) publicURL(raw string, devMode bool) *url.URL {
	u, err := url.Parse(raw)
	// The value is not quoted, since it could hold a password by mistake.
	switch {
	case err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http"):
		l.invalid(envPublicURL, "must be a URL such as https://forge.example.com")
	case u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Trim(u.Path, "/") != "":
		l.invalid(envPublicURL, "must not have a user, path, query or fragment")
	case u.Scheme == "http" && (!devMode || !isLocalhost(u.Hostname())):
		l.invalid(envPublicURL, "must use https, only %s=true allows http and only on localhost", envDevMode)
	default:
		u.Path, u.RawPath = "", ""
		return u
	}
	return nil
}

func isLocalhost(host string) bool {
	host = strings.ToLower(host)
	if host == "localhost" || strings.HasSuffix(host, ".localhost") {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func (l *loader) address(name, def string) string {
	v := l.String(name, def)
	_, port, err := net.SplitHostPort(v)
	if err == nil {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	if err != nil {
		l.invalid(name, "must have the form host:port, such as %s", def)
	}
	return v
}

// prefixes reads a comma separated list of addresses and CIDR ranges. The
// word none means an empty list.
func (l *loader) prefixes(name, def string) []netip.Prefix {
	v := l.String(name, def)
	if strings.TrimSpace(v) == "none" {
		return nil
	}
	var out []netip.Prefix
	for part := range strings.SplitSeq(v, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(part)
		if err != nil {
			addr, addrErr := netip.ParseAddr(part)
			if addrErr != nil {
				l.invalid(name, "%q is not an address or a CIDR range", part)
				continue
			}
			prefix = netip.PrefixFrom(addr, addr.BitLen())
		}
		out = append(out, prefix.Masked())
	}
	return out
}

// resolvers reads a comma separated list of IP addresses, each with an optional
// port.
func (l *loader) resolvers(name string) []netip.AddrPort {
	var servers []netip.AddrPort
	for entry := range strings.SplitSeq(l.String(name, ""), ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		if addr, err := netip.ParseAddr(entry); err == nil {
			servers = append(servers, netip.AddrPortFrom(addr, 53))
		} else if server, err := netip.ParseAddrPort(entry); err == nil && server.Port() != 0 {
			servers = append(servers, server)
		} else {
			l.invalid(name, "%q is not an IP address with an optional port", entry)
		}
	}
	return servers
}

// serveConfig is everything the serve command reads.
type serveConfig struct {
	publicURL   *url.URL
	databaseURL secret.String
	keys        *secrets.Keyring
	caDir       string
	httpAddr    string
	agentAddr   string
	metricsAddr string
	logLevel    string
	devMode     bool
	proxies     []netip.Prefix
	// acmeEmail is given to certificate authorities by the servers.
	acmeEmail  string
	installDir string
	// dnsResolvers is empty to use the system resolver.
	dnsResolvers []netip.AddrPort
}

func (a *app) serveConfig() (serveConfig, error) {
	l := a.loader()
	c := serveConfig{
		devMode:     l.Bool(envDevMode, false),
		databaseURL: l.databaseURL(),
		keys:        l.keyring(),
		caDir:       l.Required(envCADir),
		httpAddr:    l.address(envHTTPAddr, "127.0.0.1:8080"),
		agentAddr:   l.address(envAgentAddr, ":7443"),
		metricsAddr: l.address(envMetricsAddr, "127.0.0.1:9090"),
		logLevel:    l.logLevel(),
		proxies:     l.prefixes(envTrustedProxies, defaultTrustedProxies),
		installDir:  l.String(envInstallDir, defaultInstallDir),
		acmeEmail:   l.String(envACMEEmail, ""),
	}
	c.dnsResolvers = l.resolvers(envDNSResolvers)
	if raw := l.Required(envPublicURL); raw != "" {
		c.publicURL = l.publicURL(raw, c.devMode)
	}
	return c, l.err()
}

// logAttrs describes the configuration without secret values.
func (c serveConfig) logAttrs(getenv func(string) string) slog.Attr {
	proxies := make([]string, len(c.proxies))
	for i, p := range c.proxies {
		proxies[i] = p.String()
	}
	return slog.Group("config",
		slog.String("public_url", c.publicURL.String()),
		slog.String("database_url_file", getenv(envDatabaseURLFile)),
		slog.String("master_key_file", getenv(envMasterKeyFile)),
		slog.String("ca_dir", c.caDir),
		slog.String("http_addr", c.httpAddr),
		slog.String("agent_addr", c.agentAddr),
		slog.String("metrics_addr", c.metricsAddr),
		slog.String("log_level", c.logLevel),
		slog.Bool("dev_mode", c.devMode),
		slog.String("trusted_proxies", strings.Join(proxies, ",")),
		slog.String("install_dir", c.installDir),
		slog.Any("dns_resolvers", c.dnsResolvers),
		slog.String("acme_email", c.acmeEmail),
	)
}
