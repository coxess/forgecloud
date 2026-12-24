/**
 * Starts the standalone build the way the production image does.
 * Run `bun run build` first. PORT and HOSTNAME are read by the Next.js server.
 */
import { cpSync, existsSync } from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const root = path.resolve(import.meta.dirname, '..');
const standalone = path.join(root, '.next', 'standalone');

// Next.js leaves static assets out of the standalone folder.
for (const [from, to] of [
  ['.next/static', '.next/static'],
  ['public', 'public'],
]) {
  const source = path.join(root, from);
  if (existsSync(source)) cpSync(source, path.join(standalone, to), { recursive: true });
}

await import(pathToFileURL(path.join(standalone, 'server.js')).href);
