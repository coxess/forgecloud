import { afterEach, describe, expect, test } from 'bun:test';
import { createApiClient, unwrap } from './client';
import { ApiError, describeError, isRetryable, isSessionExpired, NetworkError } from './errors';

const realFetch = globalThis.fetch;
afterEach(() => {
  globalThis.fetch = realFetch;
});

const api = createApiClient('http://api.test/api/v1');

function respond(handler: (request: Request) => Response) {
  const seen: Request[] = [];
  globalThis.fetch = (async (input: Request) => {
    seen.push(input);
    return handler(input);
  }) as typeof fetch;
  return seen;
}

const problem = (status: number, body: object, headers: Record<string, string> = {}) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/problem+json', ...headers },
  });

const failure = async (promise: Promise<unknown>) => promise.then(() => undefined, (error: unknown) => error);

describe('api client', () => {
  test('unsafe requests declare JSON even without a body', async () => {
    const seen = respond(() => new Response(null, { status: 204 }));
    await unwrap(api.POST('/auth/logout'));
    expect(seen[0]?.headers.get('content-type')).toBe('application/json');
  });

  test('problem responses keep code, field errors, request id and retry delay', async () => {
    respond(() =>
      problem(
        429,
        { type: 'about:blank', title: 'Too Many Requests', status: 429, code: 'rate_limited', request_id: 'req_1' },
        { 'Retry-After': '12' },
      ),
    );
    const error = await failure(unwrap(api.GET('/auth/me')));
    expect(error).toBeInstanceOf(ApiError);
    expect(error).toMatchObject({ status: 429, code: 'rate_limited', requestId: 'req_1', retryAfterSeconds: 12 });
    expect(describeError(error)).toEqual({
      title: 'Too many requests',
      message: 'Try again in 12 seconds.',
      reference: 'req_1',
    });
  });

  test('a non-problem 500, as from the proxy, is unavailable and retryable', async () => {
    respond(() => new Response('Internal Server Error', { status: 500 }));
    const error = await failure(unwrap(api.GET('/auth/me')));
    expect(error).toMatchObject({ status: 500, code: 'service_unavailable' });
    expect(isRetryable(error)).toBe(true);
    expect(isSessionExpired(error)).toBe(false);
  });

  test('only a missing session triggers the login redirect', async () => {
    respond(() => problem(401, { code: 'unauthenticated' }));
    expect(isSessionExpired(await failure(unwrap(api.GET('/auth/me'))))).toBe(true);
    respond(() => problem(401, { code: 'invalid_credentials' }));
    expect(isSessionExpired(await failure(unwrap(api.GET('/auth/me'))))).toBe(false);
  });

  test('fetch failures become NetworkError', async () => {
    globalThis.fetch = (async () => {
      throw new TypeError('Failed to fetch');
    }) as unknown as typeof fetch;
    const error = await failure(unwrap(api.GET('/auth/me')));
    expect(error).toBeInstanceOf(NetworkError);
    expect(describeError(error).title).toBe('Cannot reach ForgeCloud');
  });

  test('an unreadable success body is an API error, not a network error', async () => {
    respond(() => new Response('<html>', { status: 200, headers: { 'Content-Type': 'application/json' } }));
    expect(await failure(unwrap(api.GET('/auth/me')))).toMatchObject({ code: 'bad_response' });
  });
});
