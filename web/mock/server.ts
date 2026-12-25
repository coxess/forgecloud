/**
 * In-memory stand-in for the Control Plane, for development and smoke tests only.
 * Payloads are typed with the generated schema, so `bun run typecheck` fails if
 * the mock drifts from api/openapi.yaml.
 *
 * Run with `bun run mock`. Environment:
 *   MOCK_PORT              listen port, default 8080
 *   MOCK_CONNECT_AFTER_MS  a new server comes online after this long, default 20000
 *
 * Sign in as admin@example.com or member@example.com with the password below.
 */
import { randomBytes, randomUUID } from 'node:crypto';
import { createServer, type IncomingMessage, type ServerResponse } from 'node:http';
import { pathToFileURL } from 'node:url';
import type { components } from '../src/lib/api/schema.gen.ts';
import { createPhase2Mock } from './phase2.ts';

type Schemas = components['schemas'];
type Server = Schemas['Server'];
type User = Schemas['User'];

export const MOCK_PASSWORD = 'correct horse battery staple';
export const MOCK_BOOTSTRAP_TOKEN = 'fcb_mock_bootstrap_token';

interface Reply {
  status: number;
  body?: unknown;
  headers?: Record<string, string>;
}

class Problem extends Error {
  readonly status: number;
  readonly code: string;
  readonly errors: Schemas['FieldError'][];

  constructor(status: number, code: string, detail: string, errors: Schemas['FieldError'][] = []) {
    super(detail);
    this.status = status;
    this.code = code;
    this.errors = errors;
  }
}

const invalid = (field: string, code: string, message: string) =>
  new Problem(422, 'validation_failed', 'One or more fields are invalid.', [{ field, code, message }]);

const ago = (ms: number) => new Date(Date.now() - ms).toISOString();

function sampleMetrics(cpu: number): Schemas['ServerMetrics'] {
  const jitter = () => Math.random() * 6 - 3;
  return {
    sampled_at: new Date().toISOString(),
    cpu_percent: Math.max(0, Math.min(100, cpu + jitter())),
    memory_used_bytes: Math.round((2 + Math.random() / 4) * 1024 ** 3),
    memory_total_bytes: 8 * 1024 ** 3,
    disk_used_bytes: 20 * 1024 ** 3,
    disk_total_bytes: 80 * 1024 ** 3,
  };
}

function newServer(fields: Partial<Server> & Pick<Server, 'name'>): Server {
  return {
    id: randomUUID(),
    status: 'pending',
    public_ipv4: null,
    public_ipv6: null,
    agent_version: null,
    agent_outdated: false,
    last_seen_at: null,
    metrics: null,
    routes_in_sync: true,
    created_at: new Date().toISOString(),
    ...fields,
  };
}

export function createMockApi({ connectAfterMs = 20_000 } = {}) {
  const users: Array<{ user: User; password: string }> = [
    {
      user: { id: randomUUID(), email: 'admin@example.com', display_name: 'Ada Admin', instance_role: 'admin' },
      password: MOCK_PASSWORD,
    },
    {
      user: { id: randomUUID(), email: 'member@example.com', display_name: 'Mel Member', instance_role: 'member' },
      password: MOCK_PASSWORD,
    },
  ];
  const sessions = new Map<string, User>();
  let bootstrapUsed = false;
  let failWith: number | undefined;

  // Newest first, as the list endpoint returns them.
  const servers: Server[] = [
    newServer({ name: 'nyc-3', public_ipv4: '198.51.100.30', created_at: ago(5 * 60_000) }),
    newServer({
      name: 'ams-2',
      status: 'offline',
      public_ipv4: '198.51.100.20',
      public_ipv6: '2001:db8::20',
      agent_version: '0.1.0',
      agent_outdated: true,
      last_seen_at: ago(12 * 60_000),
      metrics: { ...sampleMetrics(70), sampled_at: ago(12 * 60_000) },
      routes_in_sync: false,
      created_at: ago(2 * 86_400_000),
    }),
    newServer({
      name: 'fra-1',
      status: 'online',
      public_ipv4: '203.0.113.10',
      agent_version: '0.1.0',
      last_seen_at: ago(0),
      metrics: sampleMetrics(12.5),
      created_at: ago(9 * 86_400_000),
    }),
    newServer({ name: 'old-0', status: 'revoked', public_ipv4: '192.0.2.40', created_at: ago(30 * 86_400_000) }),
  ];
  const connectsAt = new Map<string, number>();

  /** Simulates heartbeats: fresh samples, and new servers coming online. */
  function refresh(server: Server): Server {
    const due = connectsAt.get(server.id);
    if (due !== undefined && Date.now() >= due) {
      connectsAt.delete(server.id);
      server.status = 'online';
      server.agent_version = '0.1.0';
    }
    if (server.status === 'online') {
      server.last_seen_at = new Date().toISOString();
      server.metrics = sampleMetrics(server.metrics?.cpu_percent ?? 8);
    }
    return server;
  }

  function findServer(id: string): Server {
    const server = servers.find((candidate) => candidate.id === id);
    if (!server) throw new Problem(404, 'not_found', 'The server does not exist.');
    return refresh(server);
  }

  function enrollment(): Schemas['Enrollment'] {
    return {
      command:
        'curl -fsSL https://forge.example.com/install/agent.sh -o agent.sh && sudo sh agent.sh ' +
        `--server forge.example.com:7443 --ca-pin sha256:${randomBytes(32).toString('hex')}`,
      token: `fce_${randomBytes(32).toString('base64url')}`,
      expires_at: new Date(Date.now() + 30 * 60_000).toISOString(),
    };
  }

  function startSession(user: User, status: number): Reply {
    const token = randomBytes(32).toString('base64url');
    sessions.set(token, user);
    return {
      status,
      body: { user } satisfies Schemas['SessionResponse'],
      headers: { 'Set-Cookie': `__Host-fc_session=${token}; Path=/; Secure; HttpOnly; SameSite=Lax` },
    };
  }

  const sessionToken = (request: IncomingMessage) =>
    /(?:^|;\s*)__Host-fc_session=([^;]+)/.exec(request.headers.cookie ?? '')?.[1];

  function requireUser(request: IncomingMessage): User {
    const user = sessions.get(sessionToken(request) ?? '');
    if (!user) throw new Problem(401, 'unauthenticated', 'Sign in to continue.');
    return user;
  }

  function requireAdmin(request: IncomingMessage): User {
    const user = requireUser(request);
    if (user.instance_role !== 'admin') throw new Problem(403, 'forbidden', 'Administrators only.');
    return user;
  }

  /** Members see servers granted to their projects. The mock grants them fra-1. */
  const visibleTo = (user: User) =>
    servers.filter((server) => user.instance_role === 'admin' || server.name === 'fra-1');

  const phase2 = createPhase2Mock(
    (status, code, detail) => new Problem(status, code, detail),
    () => servers,
  );

  function route(method: string, url: URL, request: IncomingMessage, body: Record<string, unknown>): Reply {
    const path = url.pathname.replace(/^\/api\/v1/, '');
    const text = (field: string) => (typeof body[field] === 'string' ? (body[field] as string) : '');

    if (method === 'POST' && path === '/auth/bootstrap') {
      if (text('token') !== MOCK_BOOTSTRAP_TOKEN || bootstrapUsed) {
        throw new Problem(403, 'forbidden', 'The bootstrap token is invalid or already used.');
      }
      if (text('password').length < 12) {
        throw invalid('password', 'too_short', 'Use at least 12 characters.');
      }
      bootstrapUsed = true;
      const user: User = {
        id: randomUUID(),
        email: text('email'),
        display_name: text('display_name'),
        instance_role: 'admin',
      };
      users.push({ user, password: text('password') });
      return startSession(user, 201);
    }

    if (method === 'POST' && path === '/auth/login') {
      const match = users.find(
        (entry) => entry.user.email === text('email') && entry.password === text('password'),
      );
      if (!match) throw new Problem(401, 'invalid_credentials', 'Invalid email or password.');
      return startSession(match.user, 200);
    }

    if (method === 'POST' && path === '/auth/logout') {
      requireUser(request);
      sessions.delete(sessionToken(request) ?? '');
      return {
        status: 204,
        headers: { 'Set-Cookie': '__Host-fc_session=; Path=/; Secure; HttpOnly; SameSite=Lax; Max-Age=0' },
      };
    }

    if (method === 'GET' && path === '/auth/me') {
      return { status: 200, body: { user: requireUser(request) } satisfies Schemas['SessionResponse'] };
    }

    if (method === 'GET' && path === '/overview') {
      const visible = visibleTo(requireUser(request)).map(refresh);
      const count = (status: Server['status']) => visible.filter((server) => server.status === status).length;
      return {
        status: 200,
        body: {
          servers: {
            total: visible.length,
            online: count('online'),
            offline: count('offline'),
            pending: count('pending'),
            revoked: count('revoked'),
          },
        } satisfies Schemas['Overview'],
      };
    }

    if (method === 'GET' && path === '/servers') {
      const visible = visibleTo(requireUser(request));
      const limit = Math.min(100, Math.max(1, Number(url.searchParams.get('limit') ?? 50) || 50));
      const offset = Number(Buffer.from(url.searchParams.get('cursor') ?? '', 'base64url').toString() || 0);
      const next = offset + limit;
      return {
        status: 200,
        body: {
          items: visible.slice(offset, next).map(refresh),
          next_cursor: next < visible.length ? Buffer.from(String(next)).toString('base64url') : null,
        } satisfies Schemas['ServerList'],
      };
    }

    if (method === 'POST' && path === '/servers') {
      requireAdmin(request);
      const unknown = Object.keys(body).find((key) => !['name', 'public_ipv4', 'public_ipv6'].includes(key));
      if (unknown) throw new Problem(400, 'malformed_request', `Unknown field ${unknown}.`);
      const name = text('name').trim();
      if (!name || name.length > 63) throw invalid('name', 'invalid_length', 'Use 1 to 63 characters.');
      if (!text('public_ipv4') && !text('public_ipv6')) {
        throw invalid('public_ipv4', 'required', 'At least one public address is required.');
      }
      if (text('public_ipv4') && !/^(\d{1,3}\.){3}\d{1,3}$/.test(text('public_ipv4'))) {
        throw invalid('public_ipv4', 'invalid_address', 'Enter a valid IPv4 address.');
      }
      if (servers.some((server) => server.name === name)) {
        throw new Problem(409, 'already_exists', 'A server with this name already exists.');
      }
      const server = newServer({
        name,
        public_ipv4: text('public_ipv4') || null,
        public_ipv6: text('public_ipv6') || null,
      });
      servers.unshift(server);
      connectsAt.set(server.id, Date.now() + connectAfterMs);
      return {
        status: 201,
        body: { server, enrollment: enrollment() } satisfies Schemas['CreateServerResponse'],
      };
    }

    const match = /^\/servers\/([^/]+)(\/enrollment-tokens)?$/.exec(path);
    if (match?.[1]) {
      const [, id, action] = match;
      if (method === 'GET' && !action) {
        const user = requireUser(request);
        const server = findServer(id);
        if (!visibleTo(user).includes(server)) throw new Problem(404, 'not_found', 'The server does not exist.');
        return { status: 200, body: server satisfies Server };
      }
      if (method === 'POST' && action) {
        requireAdmin(request);
        const server = findServer(id);
        connectsAt.set(server.id, Date.now() + connectAfterMs);
        return { status: 201, body: enrollment() };
      }
    }

    if (/^\/(projects|applications|domains|deployments)(\/|$)/.test(path)) {
      const reply = phase2(method, url, requireUser(request), body);
      if (reply) return reply;
    }

    throw new Problem(404, 'not_found', 'No such endpoint.');
  }

  /** The CSRF layers from docs/04-api/authentication.md, for unsafe methods. */
  function checkOrigin(request: IncomingMessage) {
    if (request.method === 'GET' || request.method === 'HEAD') return;
    const site = request.headers['sec-fetch-site'];
    if (site !== undefined && site !== 'same-origin' && site !== 'none') {
      throw new Problem(403, 'cross_origin_request', 'Cross-origin request rejected.');
    }
    if (!request.headers['content-type']?.startsWith('application/json')) {
      throw new Problem(400, 'malformed_request', 'Content-Type must be application/json.');
    }
  }

  async function readBody(request: IncomingMessage): Promise<Record<string, unknown>> {
    let raw = '';
    for await (const chunk of request) {
      raw += chunk;
      if (raw.length > 1_048_576) throw new Problem(400, 'malformed_request', 'Body too large.');
    }
    if (!raw) return {};
    try {
      const parsed: unknown = JSON.parse(raw);
      if (typeof parsed === 'object' && parsed !== null) return parsed as Record<string, unknown>;
    } catch {
      // Falls through to the problem below.
    }
    throw new Problem(400, 'malformed_request', 'The body is not a JSON object.');
  }

  function send(response: ServerResponse, requestId: string, reply: Reply, type = 'application/json') {
    response.writeHead(reply.status, {
      'Content-Type': type,
      'Cache-Control': 'no-store',
      'X-Request-ID': requestId,
      ...reply.headers,
    });
    response.end(reply.body === undefined ? undefined : JSON.stringify(reply.body));
  }

  const server = createServer(async (request, response) => {
    const requestId = `req_${randomBytes(6).toString('hex')}`;
    const url = new URL(request.url ?? '/', 'http://mock');
    try {
      const body = await readBody(request);
      // Test controls, reachable only on the mock port because the dashboard proxies /api alone.
      if (url.pathname === '/__mock/fail') {
        failWith = typeof body.status === 'number' ? body.status : undefined;
        return send(response, requestId, { status: 204 });
      }
      if (url.pathname === '/__mock/expire-sessions') {
        sessions.clear();
        return send(response, requestId, { status: 204 });
      }
      if (failWith !== undefined) throw new Problem(failWith, 'service_unavailable', 'Injected failure.');
      checkOrigin(request);
      send(response, requestId, route(request.method ?? 'GET', url, request, body));
    } catch (error) {
      const problem =
        error instanceof Problem ? error : new Problem(500, 'internal_error', 'Internal mock error.');
      if (!(error instanceof Problem)) console.error(error);
      const payload: Schemas['Problem'] = {
        type: 'about:blank',
        title: problem.status >= 500 ? 'Internal Server Error' : 'Request failed',
        status: problem.status,
        code: problem.code,
        detail: problem.message,
        request_id: requestId,
        ...(problem.errors.length > 0 ? { errors: problem.errors } : {}),
      };
      send(response, requestId, { status: problem.status, body: payload }, 'application/problem+json');
    }
  });

  return server;
}

if (import.meta.url === pathToFileURL(process.argv[1] ?? '').href) {
  const port = Number(process.env.MOCK_PORT ?? 8080);
  const connectAfterMs = Number(process.env.MOCK_CONNECT_AFTER_MS ?? 20_000);
  createMockApi({ connectAfterMs }).listen(port, '127.0.0.1', () => {
    console.log(`ForgeCloud mock API on http://127.0.0.1:${port}/api/v1`);
  });
}
