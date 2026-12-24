/**
 * Content Security Policy for dashboard pages, per
 * docs/05-security/security-architecture.md (HTTP).
 */
export function contentSecurityPolicy(nonce: string, { development = false } = {}): string {
  const directives: Array<[string, ...string[]]> = [
    ['default-src', "'self'"],
    [
      'script-src',
      "'self'",
      `'nonce-${nonce}'`,
      "'strict-dynamic'",
      // React's development build uses eval for stack traces.
      ...(development ? ["'unsafe-eval'"] : []),
    ],
    // The development overlay injects styles without a nonce.
    ['style-src', "'self'", development ? "'unsafe-inline'" : `'nonce-${nonce}'`],
    ['img-src', "'self'", 'data:', 'blob:'],
    ['font-src', "'self'"],
    ['connect-src', "'self'"],
    ['object-src', "'none'"],
    ['base-uri', "'self'"],
    ['form-action', "'self'"],
    ['frame-ancestors', "'none'"],
  ];
  return directives.map((directive) => directive.join(' ')).join('; ');
}
