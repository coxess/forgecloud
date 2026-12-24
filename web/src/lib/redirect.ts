const BASE = 'http://forgecloud.invalid';

/**
 * Returns `value` only if it is a path inside this dashboard. Protects the
 * `?next=` parameter against open redirects and redirect loops.
 */
export function safeRedirectPath(value: unknown, fallback = '/'): string {
  if (typeof value !== 'string' || !value.startsWith('/') || value.includes('\\')) return fallback;
  let url: URL;
  try {
    url = new URL(value, BASE);
  } catch {
    return fallback;
  }
  // "/..//evil.example" normalises to a protocol-relative path, so check the result too.
  if (url.origin !== BASE || url.pathname.startsWith('//')) return fallback;
  if (url.pathname === '/login' || url.pathname === '/setup') return fallback;
  return `${url.pathname}${url.search}${url.hash}`;
}

export function loginPath(currentPath: string): string {
  const next = safeRedirectPath(currentPath);
  return next === '/' ? '/login' : `/login?next=${encodeURIComponent(next)}`;
}
