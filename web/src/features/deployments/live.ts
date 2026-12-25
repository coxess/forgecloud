import type { DeploymentLogLine } from '@/lib/api/types';

/** The subset of WebSocket this module uses, so tests can fake it. */
export interface SocketLike {
  onopen: (() => void) | null;
  onmessage: ((event: { data: unknown }) => void) | null;
  onclose: (() => void) | null;
  send(data: string): void;
  close(): void;
}

export interface DeploymentFeed {
  deploymentId: string;
  /** Read on each connect, so a reconnect resumes where the lines stop. */
  afterSeq: () => number;
  onLines: (lines: DeploymentLogLine[]) => void;
  onStatus: () => void;
  /** True while both subscriptions are confirmed. The caller polls otherwise. */
  onLive: (live: boolean) => void;
}

const RETRY_MIN_MS = 2_000;
const RETRY_MAX_MS = 30_000;

/**
 * Subscribes to a deployment over /api/v1/ws (docs/04-api/api-overview.md) and
 * reconnects with backoff. Returns a function that stops it.
 */
export function watchDeployment(
  feed: DeploymentFeed,
  open: () => SocketLike,
  schedule: (run: () => void, ms: number) => () => void = (run, ms) => {
    const timer = setTimeout(run, ms);
    return () => clearTimeout(timer);
  },
): () => void {
  let socket: SocketLike | undefined;
  let cancelRetry: (() => void) | undefined;
  let delay = RETRY_MIN_MS;
  let stopped = false;

  function connect() {
    const confirmed = new Set<string>();
    let current: SocketLike;
    try {
      current = open();
    } catch {
      retry();
      return;
    }
    socket = current;
    const subscribe = (id: string, topic: string, extra?: object) =>
      current.send(JSON.stringify({ type: 'subscribe', id, topic, resource_id: feed.deploymentId, ...extra }));

    current.onopen = () => {
      subscribe('status', 'deployment.status');
      subscribe('logs', 'deployment.logs', { after_seq: feed.afterSeq() });
    };
    current.onmessage = ({ data }) => {
      if (stopped) return;
      const message = parseMessage(data);
      if (!message) return;
      if (message.type === 'subscribed') {
        confirmed.add(message.id);
        if (confirmed.size === 2) {
          delay = RETRY_MIN_MS;
          feed.onLive(true);
        }
      } else if (message.type === 'event') {
        if (message.topic === 'deployment.status') feed.onStatus();
        else if (message.topic === 'deployment.logs' && isLogLine(message.data)) feed.onLines([message.data]);
      } else if (message.type === 'error') {
        // Reconnecting subscribes again. Polling covers the meantime.
        current.close();
      } else if (message.type === 'end') {
        // REST confirms the final state and any remaining lines.
        feed.onLive(false);
        feed.onStatus();
      }
    };
    current.onclose = () => {
      if (stopped) return;
      feed.onLive(false);
      retry();
    };
  }

  function retry() {
    cancelRetry = schedule(connect, delay);
    delay = Math.min(delay * 2, RETRY_MAX_MS);
  }

  connect();
  return () => {
    stopped = true;
    cancelRetry?.();
    socket?.close();
  };
}

interface ServerMessage {
  type: string;
  id: string;
  topic?: string;
  data?: unknown;
}

function parseMessage(data: unknown): ServerMessage | undefined {
  if (typeof data !== 'string') return undefined;
  try {
    const value: unknown = JSON.parse(data);
    return typeof value === 'object' && value !== null && 'type' in value ? (value as ServerMessage) : undefined;
  } catch {
    return undefined;
  }
}

function isLogLine(value: unknown): value is DeploymentLogLine {
  return (
    typeof value === 'object' &&
    value !== null &&
    'seq' in value &&
    typeof value.seq === 'number' &&
    'content' in value &&
    typeof value.content === 'string'
  );
}
