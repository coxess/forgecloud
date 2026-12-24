import { expect, test } from 'bun:test';
import { formatBytes, formatCountdown, formatPercent, formatRelative, percentOf } from './format';

test('formatBytes uses binary units', () => {
  expect(formatBytes(0)).toBe('0 B');
  expect(formatBytes(1023)).toBe('1023 B');
  expect(formatBytes(2 * 1024 ** 3)).toBe('2.0 GiB');
  expect(formatBytes(150 * 1024 ** 2)).toBe('150 MiB');
});

test('percentages are clamped and survive a zero total', () => {
  expect(percentOf(1, 4)).toBe(25);
  expect(percentOf(5, 0)).toBe(0);
  expect(percentOf(9, 4)).toBe(100);
  expect(formatPercent(12.54)).toBe('12.5%');
  expect(formatPercent(Number.NaN)).toBe('0.0%');
});

test('formatRelative is measured from the given time', () => {
  const now = Date.parse('2026-12-23T09:00:00Z');
  expect(formatRelative('2026-12-23T08:59:58Z', now)).toBe('just now');
  expect(formatRelative('2026-12-23T08:59:30Z', now)).toBe('30 seconds ago');
  expect(formatRelative('2026-12-23T08:48:00Z', now)).toBe('12 minutes ago');
  expect(formatRelative('2026-12-21T09:00:00Z', now)).toBe('2 days ago');
  expect(formatRelative('not a date', now)).toBe('Unknown');
});

test('formatCountdown never goes negative', () => {
  expect(formatCountdown(30 * 60_000)).toBe('30:00');
  expect(formatCountdown(61_500)).toBe('1:02');
  expect(formatCountdown(-5)).toBe('0:00');
});
