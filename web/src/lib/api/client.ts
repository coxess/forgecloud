import createClient, { type Middleware } from 'openapi-fetch';
import { ApiError, NetworkError } from './errors';
import type { paths } from './schema.gen';

const REQUEST_TIMEOUT_MS = 15_000;

/**
 * Unsafe methods always declare a JSON content type, one of the CSRF layers in
 * docs/04-api/authentication.md, including requests without a body.
 */
const requireJson: Middleware = {
  onRequest({ request }) {
    if (request.method !== 'GET' && request.method !== 'HEAD') {
      request.headers.set('Content-Type', 'application/json');
    }
    return request;
  },
};

function fetchWithDeadline(request: Request): Promise<Response> {
  const deadline = AbortSignal.timeout(REQUEST_TIMEOUT_MS);
  // AbortSignal.any is missing from the oldest browsers Next.js supports.
  const signal =
    typeof AbortSignal.any === 'function' ? AbortSignal.any([request.signal, deadline]) : deadline;
  return fetch(request, { signal });
}

export function createApiClient(baseUrl: string) {
  const client = createClient<paths>({ baseUrl, fetch: fetchWithDeadline });
  client.use(requireJson);
  return client;
}

/** Same origin: Caddy routes /api in production, next.config.ts proxies in development. */
export const api = createApiClient('/api/v1');

interface Result<T> {
  data?: T;
  error?: unknown;
  response: Response;
}

/** Turns an openapi-fetch result into data, or throws ApiError or NetworkError. */
export async function unwrap<T>(pending: Promise<Result<T>>): Promise<T> {
  let result: Result<T>;
  try {
    result = await pending;
  } catch (cause) {
    // A success status with an unreadable body, for example a proxy's HTML page.
    if (cause instanceof SyntaxError) {
      throw new ApiError({ status: 502, code: 'bad_response', detail: 'Invalid API response.' });
    }
    throw new NetworkError(cause);
  }
  if (!result.response.ok) {
    throw ApiError.from(result.response, result.error);
  }
  return result.data as T;
}
