import { describe, expect, test } from 'bun:test';
import type { ApplicationAction } from '@/lib/api/types';
import { actionSummary, availableActions, isActionRunning } from './actions';

const action = (status: ApplicationAction['status'], error: ApplicationAction['error'] = null): ApplicationAction => ({
  type: 'stop',
  status,
  error,
  created_at: '2026-01-01T00:00:00Z',
  finished_at: null,
});
const active = { id: 'a' } as never;

describe('lifecycle actions', () => {
  test('are offered by application state', () => {
    expect(availableActions({ status: 'not_deployed', active_deployment: null })).toEqual([]);
    expect(availableActions({ status: 'stopped', active_deployment: active })).toEqual(['start']);
    expect(availableActions({ status: 'crashed', active_deployment: active })).toEqual(['restart', 'stop']);
  });

  test('report progress and failure, not success', () => {
    expect(isActionRunning(action('dispatched'))).toBe(true);
    expect(isActionRunning(null)).toBe(false);
    expect(actionSummary(action('pending'))).toBe('Stop in progress…');
    expect(actionSummary(action('failed', { code: 'x', message: 'no container' }))).toBe('Stop failed: no container');
    expect(actionSummary(action('succeeded'))).toBeNull();
  });
});
