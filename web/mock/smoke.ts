/**
 * Smoke test of the production build against the mock API: security headers,
 * CSP nonces, pages, the /api proxy and the app's own API client.
 *
 *   bun run build && bun run smoke
 *
 * The mock listens on the port the build proxies /api to (FORGECLOUD_API_URL at
 * build time, default 8080).
 */
/// <reference types="bun" />
import { spawn } from 'node:child_process';
import { readFileSync } from 'node:fs';
import { createServer, type AddressInfo } from 'node:net';
import path from 'node:path';
import type { Middleware } from 'openapi-fetch';
import { createApiClient, unwrap } from '../src/lib/api/client';
import { ApiError, isRetryable, isSessionExpired, NetworkError } from '../src/lib/api/errors';
import { createMockApi, MOCK_BOOTSTRAP_TOKEN, MOCK_PASSWORD } from './server';

const root = path.resolve(import.meta.dirname, '..');
let failures = 0;
let passes = 0;

function check(name: string, ok: boolean, detail?: unknown) {
  if (ok) passes += 1;
  else failures += 1;
  console.log(`${ok ? 'PASS' : 'FAIL'} ${name}${ok || detail === undefined ? '' : ` -> ${JSON.stringify(detail)}`}`);
}

async function rejects(promise: Promise<unknown>): Promise<unknown> {
  try {
    await promise;
  } catch (error) {
    return error;
  }
  return undefined;
}

const freePort = () =>
  new Promise<number>((resolve) => {
    const probe = createServer().listen(0, '127.0.0.1', () => {
      const { port } = probe.address() as AddressInfo;
      probe.close(() => resolve(port));
    });
  });

function proxyTarget(): URL {
  const manifest = JSON.parse(readFileSync(path.join(root, '.next', 'routes-manifest.json'), 'utf8'));
  const rewrites = Array.isArray(manifest.rewrites)
    ? manifest.rewrites
    : [...manifest.rewrites.beforeFiles, ...manifest.rewrites.afterFiles, ...manifest.rewrites.fallback];
  const rule = rewrites.find((rewrite: { source: string }) => rewrite.source === '/api/:path*');
  if (!rule) throw new Error('The build has no /api rewrite.');
  return new URL(rule.destination.replace('/api/:path*', ''));
}

const target = proxyTarget();
const mock = createMockApi({ connectAfterMs: 1_000 });
await new Promise<void>((resolve, reject) => {
  mock.once('error', reject);
  mock.listen(Number(target.port || 80), target.hostname, resolve);
});

const port = await freePort();
const base = `http://127.0.0.1:${port}`;
const app = spawn('node', [path.join(root, 'scripts', 'start.mjs')], {
  env: { ...process.env, PORT: String(port), HOSTNAME: '127.0.0.1', NEXT_TELEMETRY_DISABLED: '1' },
  stdio: ['ignore', 'pipe', 'pipe'],
});
let serverLog = '';
app.stdout.on('data', (chunk) => (serverLog += chunk));
app.stderr.on('data', (chunk) => (serverLog += chunk));

async function waitForServer() {
  for (let attempt = 0; attempt < 240; attempt += 1) {
    try {
      await fetch(`${base}/login`, { signal: AbortSignal.timeout(2_000) });
      return;
    } catch {
      if (app.exitCode !== null) break;
      await new Promise((resolve) => setTimeout(resolve, 250));
    }
  }
  throw new Error(`Server did not start:\n${serverLog}`);
}

async function checkPage(pathname: string, expectedStatus = 200): Promise<string> {
  const response = await fetch(`${base}${pathname}`);
  const html = await response.text();
  const csp = response.headers.get('content-security-policy') ?? '';
  const nonce = /'nonce-([^']+)'/.exec(csp)?.[1] ?? '';
  const scripts = [...html.matchAll(/<script\b[^>]*>/g)].map(([tag]) => tag);
  const preloads = [...html.matchAll(/<link\b[^>]*>/g)]
    .map(([tag]) => tag)
    .filter((tag) => /as="script"|rel="modulepreload"/.test(tag));
  const styles = [...html.matchAll(/<style\b[^>]*>/g)].map(([tag]) => tag);
  const styleAttributes = [...html.matchAll(/<[a-z][^<>]*\sstyle="/gi)].map(([tag]) => tag);
  const hasNonce = (tag: string) => tag.includes(`nonce="${nonce}"`);

  check(`${pathname} returns ${expectedStatus}`, response.status === expectedStatus, response.status);
  check(
    `${pathname} has a strict nonce CSP`,
    nonce.length >= 22 &&
      csp.includes("'strict-dynamic'") &&
      csp.includes("frame-ancestors 'none'") &&
      csp.includes("object-src 'none'") &&
      !csp.includes('unsafe-'),
    csp,
  );
  check(
    `${pathname} has nosniff, no-referrer and DENY headers`,
    response.headers.get('x-content-type-options') === 'nosniff' &&
      response.headers.get('referrer-policy') === 'no-referrer' &&
      response.headers.get('x-frame-options') === 'DENY' &&
      !response.headers.has('x-powered-by'),
    Object.fromEntries(response.headers),
  );
  check(
    `${pathname} nonces all ${scripts.length} scripts and ${preloads.length} preloads`,
    scripts.length > 0 && [...scripts, ...preloads].every(hasNonce),
    [...scripts, ...preloads].filter((tag) => !hasNonce(tag)),
  );
  check(
    `${pathname} has no inline styles the CSP would block`,
    styles.every(hasNonce) && styleAttributes.length === 0,
    { styles, styleAttributes },
  );
  return html;
}

function cookieJar(): Middleware & { cookie: () => string } {
  let cookie = '';
  return {
    cookie: () => cookie,
    onRequest({ request }) {
      if (cookie) request.headers.set('cookie', cookie);
      return request;
    },
    onResponse({ response }) {
      const set = response.headers.get('set-cookie');
      if (set) cookie = set.includes('Max-Age=0') ? '' : (set.split(';')[0] ?? '');
      return response;
    },
  };
}

async function checkDeploymentFlow(api: ReturnType<typeof createApiClient>) {
  const project = await unwrap(api.POST('/projects', { body: { name: 'Shop', slug: 'shop' } }));
  const servers = await unwrap(api.GET('/servers'));
  const serverId = servers.items[0]!.id;
  await unwrap(
    api.PUT('/projects/{projectId}/servers/{serverId}', {
      params: { path: { projectId: project.id, serverId } },
    }),
  );
  const application = await unwrap(
    api.POST('/projects/{projectId}/applications', {
      params: { path: { projectId: project.id } },
      body: {
        name: 'Web',
        slug: 'web',
        server_id: serverId,
        git_url: 'https://example.com/web.git',
        git_branch: 'main',
        container_port: 3000,
      },
    }),
  );
  const path = { applicationId: application.id };
  const variables = await unwrap(
    api.PATCH('/applications/{applicationId}/env', {
      params: { path },
      body: { set: [{ key: 'TOKEN', value: 'x' }] },
    }),
  );
  check('a variable is secret by default and hidden', variables.items[0]?.value === null, variables);
  const deployment = await unwrap(
    api.POST('/applications/{applicationId}/deployments', { params: { path }, body: { type: 'build' } }),
  );
  const cancelled = await unwrap(
    api.POST('/deployments/{deploymentId}/cancel', { params: { path: { deploymentId: deployment.id } } }),
  );
  const log = await unwrap(
    api.GET('/deployments/{deploymentId}/logs', { params: { path: { deploymentId: deployment.id } } }),
  );
  check('a queued deployment cancels and its log completes', cancelled.status === 'cancelled' && log.complete, log);
}

async function checkApi() {
  const api = createApiClient(`${base}/api/v1`);
  const jar = cookieJar();
  api.use(jar);

  const anonymous = await rejects(unwrap(api.GET('/auth/me')));
  check(
    'anonymous /auth/me is a session error',
    anonymous instanceof ApiError && anonymous.code === 'unauthenticated' && isSessionExpired(anonymous),
    String(anonymous),
  );

  const wrong = await rejects(
    unwrap(api.POST('/auth/login', { body: { email: 'admin@example.com', password: 'wrong-password' } })),
  );
  check(
    'wrong password is invalid_credentials, not a session error',
    wrong instanceof ApiError && wrong.code === 'invalid_credentials' && !isSessionExpired(wrong),
    String(wrong),
  );

  const login = await unwrap(
    api.POST('/auth/login', { body: { email: 'admin@example.com', password: MOCK_PASSWORD } }),
  );
  check(
    'login sets the __Host- session cookie through the proxy',
    login.user.instance_role === 'admin' && jar.cookie().startsWith('__Host-fc_session='),
    jar.cookie(),
  );
  const me = await unwrap(api.GET('/auth/me'));
  check('session is accepted', me.user.email === 'admin@example.com', me);

  const list = await unwrap(api.GET('/servers', { params: { query: { limit: 2 } } }));
  const rest = await unwrap(
    api.GET('/servers', { params: { query: { limit: 2, cursor: list.next_cursor ?? '' } } }),
  );
  check(
    'server list paginates',
    list.items.length === 2 && rest.items.length === 2 && rest.next_cursor === null,
    { first: list.items.length, rest: rest.items.length, cursor: rest.next_cursor },
  );

  const created = await unwrap(
    api.POST('/servers', { body: { name: 'smoke-1', public_ipv4: '203.0.113.50' } }),
  );
  check(
    'create returns a one-time token and expiry',
    created.enrollment.token.startsWith('fce_') &&
      new Date(created.enrollment.expires_at).getTime() > Date.now() &&
      created.server.status === 'pending',
    created,
  );
  const duplicate = await rejects(
    unwrap(api.POST('/servers', { body: { name: 'smoke-1', public_ipv4: '203.0.113.50' } })),
  );
  check('duplicate name is already_exists', duplicate instanceof ApiError && duplicate.code === 'already_exists');
  const incomplete = await rejects(unwrap(api.POST('/servers', { body: { name: 'smoke-2' } })));
  check(
    'field errors survive the proxy',
    incomplete instanceof ApiError && incomplete.fieldErrors[0]?.field === 'public_ipv4',
    String(incomplete),
  );

  const serverId = created.server.id;
  await new Promise((resolve) => setTimeout(resolve, 1_200));
  const online = await unwrap(api.GET('/servers/{serverId}', { params: { path: { serverId } } }));
  check('polled server comes online with metrics', online.status === 'online' && online.metrics !== null, online);

  const renewed = await unwrap(
    api.POST('/servers/{serverId}/enrollment-tokens', { params: { path: { serverId } } }),
  );
  check('a body-less POST is accepted and renews the token', renewed.token !== created.enrollment.token);

  const missing = await rejects(
    unwrap(api.GET('/servers/{serverId}', { params: { path: { serverId: crypto.randomUUID() } } })),
  );
  check('unknown server is not_found', missing instanceof ApiError && missing.code === 'not_found');

  const overview = await unwrap(api.GET('/overview'));
  check('overview counts servers', overview.servers.total === 5, overview);

  await checkDeploymentFlow(api);

  await unwrap(api.POST('/auth/logout'));
  const after = await rejects(unwrap(api.GET('/auth/me')));
  check('logout ends the session', isSessionExpired(after), String(after));

  const admin = await unwrap(
    api.POST('/auth/bootstrap', {
      body: {
        token: MOCK_BOOTSTRAP_TOKEN,
        email: 'root@example.com',
        display_name: 'Root',
        password: 'a long passphrase',
      },
    }),
  );
  check('bootstrap signs in the first administrator', admin.user.instance_role === 'admin');

  const control = `${target.origin}/__mock/fail`;
  await fetch(control, { method: 'POST', body: JSON.stringify({ status: 503 }) });
  const unavailable = await rejects(unwrap(api.GET('/auth/me')));
  check(
    'a 503 is retryable',
    unavailable instanceof ApiError && unavailable.status === 503 && isRetryable(unavailable),
    String(unavailable),
  );
  await fetch(control, { method: 'POST', body: '{}' });

  const closed = createApiClient(`http://127.0.0.1:${await freePort()}/api/v1`);
  const unreachable = await rejects(unwrap(closed.GET('/auth/me')));
  check('a refused connection is a NetworkError', unreachable instanceof NetworkError, String(unreachable));
}

try {
  await waitForServer();
  for (const page of ['/login?next=%2Fservers', '/setup', '/', '/servers', '/servers/new']) {
    await checkPage(page);
  }
  await checkPage(`/servers/${crypto.randomUUID()}`);
  const id = crypto.randomUUID();
  for (const page of [
    '/projects',
    `/projects/${id}`,
    `/projects/${id}/applications/new`,
    `/applications/${id}`,
    `/applications/${id}/env`,
    `/applications/${id}/domains`,
    `/applications/${id}/settings`,
    `/deployments/${id}`,
  ]) {
    await checkPage(page);
  }
  await checkPage('/no-such-page', 404);

  const first = (await fetch(`${base}/login`)).headers.get('content-security-policy');
  const second = (await fetch(`${base}/login`)).headers.get('content-security-policy');
  check('every request gets a new nonce', first !== second);

  const login = await (await fetch(`${base}/login`)).text();
  const asset = /src="(\/_next\/static\/[^"]+\.js)"/.exec(login)?.[1];
  const script = await fetch(`${base}${asset}`);
  check(
    'static scripts are served with nosniff',
    script.status === 200 && script.headers.get('x-content-type-options') === 'nosniff',
    { asset, status: script.status },
  );

  await checkApi();

  await new Promise<void>((resolve) => {
    mock.closeAllConnections();
    mock.close(() => resolve());
  });
  const down = await rejects(unwrap(createApiClient(`${base}/api/v1`).GET('/auth/me')));
  check(
    'a stopped Control Plane surfaces as unavailable, not signed out',
    down instanceof ApiError && down.status >= 500 && !isSessionExpired(down),
    String(down),
  );
} finally {
  app.kill('SIGTERM');
  if (mock.listening) {
    mock.closeAllConnections();
    mock.close();
  }
}

console.log(`\n${passes} passed, ${failures} failed`);
process.exit(failures === 0 ? 0 : 1);
