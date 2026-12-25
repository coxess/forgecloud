import type { DeploymentLogLine } from '@/lib/api/types';

/**
 * Appends lines from either REST or the WebSocket. Both deliver in order from a
 * cursor, so anything at or below the last sequence number is a duplicate.
 */
export function appendLines(
  lines: readonly DeploymentLogLine[],
  incoming: readonly DeploymentLogLine[],
): readonly DeploymentLogLine[] {
  let last = lastSeq(lines);
  const fresh = incoming.filter((line) => {
    if (line.seq <= last) return false;
    last = line.seq;
    return true;
  });
  return fresh.length > 0 ? [...lines, ...fresh] : lines;
}

export function lastSeq(lines: readonly DeploymentLogLine[]): number {
  return lines.at(-1)?.seq ?? 0;
}

// Colour and cursor codes from build tools would show as noise.
const ANSI = /\u001b\[[0-?]*[ -/]*[@-~]/g;

export const stripAnsi = (text: string) => text.replace(ANSI, '');
