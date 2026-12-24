import { expect, test } from 'bun:test';
import { ApiError, NetworkError } from '@/lib/api/errors';
import { POLL_MS, pollInterval } from './queries';
import { statusStyle } from './status-badge';

const after = (error: Error | null) => pollInterval({ state: { error } });
const apiError = (status: number, retryAfterSeconds?: number) =>
  new ApiError({ status, code: 'x', detail: 'x', retryAfterSeconds });

test('polling continues through outages and stops on client errors', () => {
  expect(after(null)).toBe(POLL_MS);
  expect(after(new NetworkError(null))).toBe(POLL_MS);
  expect(after(apiError(503))).toBe(POLL_MS);
  expect(after(apiError(404))).toBe(false);
  expect(after(apiError(429, 30))).toBe(30_000);
  expect(after(apiError(429))).toBe(POLL_MS);
});

test('unknown server statuses still have a label', () => {
  expect(statusStyle('online').label).toBe('Online');
  expect(statusStyle('draining').label).toBe('Unknown');
  expect(statusStyle('toString').label).toBe('Unknown');
});
