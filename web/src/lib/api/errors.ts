import type { FieldError, Problem } from './types';

/** An HTTP error response. Callers branch on `code`, never on the text. */
export class ApiError extends Error {
  override readonly name = 'ApiError';
  readonly status: number;
  readonly code: string;
  readonly fieldErrors: readonly FieldError[];
  readonly requestId: string | undefined;
  readonly retryAfterSeconds: number | undefined;

  constructor(init: {
    status: number;
    code: string;
    detail: string;
    fieldErrors?: readonly FieldError[];
    requestId?: string | undefined;
    retryAfterSeconds?: number | undefined;
  }) {
    super(init.detail);
    this.status = init.status;
    this.code = init.code;
    this.fieldErrors = init.fieldErrors ?? [];
    this.requestId = init.requestId;
    this.retryAfterSeconds = init.retryAfterSeconds;
  }

  static from(response: Response, body: unknown): ApiError {
    const problem = isProblem(body) ? body : undefined;
    const retryAfter = Number.parseInt(response.headers.get('Retry-After') ?? '', 10);
    return new ApiError({
      status: response.status,
      code: problem?.code ?? fallbackCode(response.status),
      detail: problem?.detail ?? problem?.title ?? `Request failed with HTTP ${response.status}.`,
      fieldErrors: Array.isArray(problem?.errors) ? problem.errors : [],
      requestId: problem?.request_id ?? response.headers.get('X-Request-ID') ?? undefined,
      retryAfterSeconds: Number.isFinite(retryAfter) ? retryAfter : undefined,
    });
  }
}

/** The request never produced a response: offline, DNS, refused or timed out. */
export class NetworkError extends Error {
  override readonly name = 'NetworkError';

  constructor(cause: unknown) {
    super('The ForgeCloud API could not be reached.', { cause });
  }
}

function isProblem(body: unknown): body is Problem {
  return typeof body === 'object' && body !== null && 'code' in body && typeof body.code === 'string';
}

function fallbackCode(status: number): string {
  switch (status) {
    case 401:
      return 'unauthenticated';
    case 403:
      return 'forbidden';
    case 404:
      return 'not_found';
    case 429:
      return 'rate_limited';
    default:
      return status >= 500 ? 'service_unavailable' : 'request_failed';
  }
}

/** True when the session is missing or expired, as opposed to a wrong password. */
export function isSessionExpired(error: unknown): boolean {
  return error instanceof ApiError && error.status === 401 && error.code !== 'invalid_credentials';
}

/** Network failures and server errors may succeed on retry. Client errors will not. */
export function isRetryable(error: unknown): boolean {
  return error instanceof NetworkError || (error instanceof ApiError && error.status >= 500);
}

export interface ErrorDescription {
  title: string;
  message: string;
  reference?: string;
}

export function describeError(error: unknown): ErrorDescription {
  if (error instanceof NetworkError) {
    return {
      title: 'Cannot reach ForgeCloud',
      message: 'Check your network connection and that the Control Plane is running.',
    };
  }
  if (!(error instanceof ApiError)) {
    return { title: 'Something went wrong', message: 'An unexpected error occurred. Try again.' };
  }
  const reference = error.requestId;
  const described = describeApiError(error);
  return reference === undefined ? described : { ...described, reference };
}

function describeApiError(error: ApiError): ErrorDescription {
  switch (error.code) {
    case 'invalid_credentials':
      return { title: 'Sign in failed', message: 'Email or password is incorrect.' };
    case 'unauthenticated':
      return { title: 'Signed out', message: 'Your session has ended. Sign in again.' };
    case 'forbidden':
      return { title: 'Not allowed', message: 'Your account does not have permission to do this.' };
    case 'not_found':
      return { title: 'Not found', message: 'It does not exist or you do not have access to it.' };
    case 'rate_limited':
      return {
        title: 'Too many requests',
        message:
          error.retryAfterSeconds === undefined
            ? 'Wait a moment and try again.'
            : `Try again in ${error.retryAfterSeconds} seconds.`,
      };
    default:
      if (error.status >= 500) {
        return {
          title: 'ForgeCloud is unavailable',
          message: `The API returned HTTP ${error.status}. Try again in a moment.`,
        };
      }
      return { title: 'Request failed', message: error.message };
  }
}
