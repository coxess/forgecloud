import { describe, expect, test } from 'bun:test';
import { loginPath, safeRedirectPath } from './redirect';

describe('safeRedirectPath', () => {
  test('keeps in-app paths with query and hash', () => {
    expect(safeRedirectPath('/servers/abc?tab=1#top')).toBe('/servers/abc?tab=1#top');
  });

  test.each([
    'https://evil.example/',
    '//evil.example',
    '/\\evil.example',
    '/\t/evil.example',
    '/..//evil.example',
    '/./..//evil.example',
    'javascript:alert(1)',
    'servers',
    '',
    undefined,
    [['/servers']], // an array value, as repeated query parameters produce
  ])('rejects %p', (value) => {
    expect(safeRedirectPath(value)).toBe('/');
  });

  test('never returns to the sign-in pages', () => {
    expect(safeRedirectPath('/login?next=/servers')).toBe('/');
    expect(safeRedirectPath('/setup')).toBe('/');
  });
});

test('loginPath encodes the return path', () => {
  expect(loginPath('/servers/a?x=1&y=2')).toBe('/login?next=%2Fservers%2Fa%3Fx%3D1%26y%3D2');
  expect(loginPath('/')).toBe('/login');
});
