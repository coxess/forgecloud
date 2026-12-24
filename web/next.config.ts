import type { NextConfig } from 'next';

// Development proxy to the Control Plane. In production Caddy routes /api to the
// Control Plane before requests reach Next.js. Rewrites are resolved at build time.
const apiUrl = (process.env.FORGECLOUD_API_URL || 'http://127.0.0.1:8080').replace(/\/+$/, '');

const config: NextConfig = {
  output: 'standalone',
  poweredByHeader: false,
  reactStrictMode: true,
  typedRoutes: true,
  // Stops next dev writing AGENTS.md into the tree.
  agentRules: false,
  images: { unoptimized: true },
  async rewrites() {
    return [{ source: '/api/:path*', destination: `${apiUrl}/api/:path*` }];
  },
  async headers() {
    return [
      {
        source: '/:path*',
        headers: [
          { key: 'X-Content-Type-Options', value: 'nosniff' },
          { key: 'Referrer-Policy', value: 'no-referrer' },
          { key: 'X-Frame-Options', value: 'DENY' },
        ],
      },
    ];
  },
};

export default config;
