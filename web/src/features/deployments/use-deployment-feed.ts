import { useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, unwrap } from '@/lib/api/client';
import { ApiError, isSessionExpired } from '@/lib/api/errors';
import type { DeploymentLogLine } from '@/lib/api/types';
import { watchDeployment, type SocketLike } from './live';
import { appendLines, lastSeq } from './log-buffer';
import { deploymentKeys } from './queries';

const PAGE = 1000;
const POLL_MS = 3_000;
// The last lines of an agent can arrive just after its result, so a log that
// reads as complete is read a few more times.
const SETTLE_READS = 3;

function openSocket(): SocketLike {
  const scheme = window.location.protocol === 'https:' ? 'wss' : 'ws';
  return new WebSocket(`${scheme}://${window.location.host}/api/v1/ws`) as unknown as SocketLike;
}

/**
 * Log lines and live state of one deployment. Stored lines come from REST. New
 * ones arrive over the WebSocket, or by polling REST while it is unavailable.
 * Mount with a key per deployment.
 */
export function useDeploymentFeed(deploymentId: string, finished: boolean) {
  const queryClient = useQueryClient();
  const [lines, setLines] = useState<readonly DeploymentLogLine[]>([]);
  const [live, setLive] = useState(false);
  const [loaded, setLoaded] = useState(false);
  const [truncated, setTruncated] = useState(false);
  const [complete, setComplete] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [attempt, setAttempt] = useState(0);
  const buffer = useRef<readonly DeploymentLogLine[]>([]);

  const append = useCallback((incoming: readonly DeploymentLogLine[]) => {
    buffer.current = appendLines(buffer.current, incoming);
    setLines(buffer.current);
  }, []);

  // REST: everything stored, then repeat while no other source delivers.
  useEffect(() => {
    const abort = new AbortController();
    let timer: ReturnType<typeof setTimeout> | undefined;
    let settle = SETTLE_READS;

    async function load() {
      let wait = POLL_MS;
      try {
        const page = await unwrap(
          api.GET('/deployments/{deploymentId}/logs', {
            params: { path: { deploymentId }, query: { after_seq: lastSeq(buffer.current), limit: PAGE } },
            signal: abort.signal,
          }),
        );
        if (abort.signal.aborted) return;
        append(page.items);
        setError(null);
        setTruncated(page.truncated);
        if (page.items.length === PAGE) wait = 0;
        else {
          setLoaded(true);
          setComplete(page.complete);
          if (page.complete ? settle-- === 0 : live) return;
        }
      } catch (cause) {
        if (abort.signal.aborted) return;
        setError(cause);
        if (isSessionExpired(cause)) {
          // Reuses the global redirect to sign in.
          void queryClient.invalidateQueries({ queryKey: deploymentKeys.detail(deploymentId) });
          return;
        }
        if (cause instanceof ApiError && cause.status < 500) {
          if (cause.status !== 429) return;
          wait = Math.max(POLL_MS, (cause.retryAfterSeconds ?? 0) * 1000);
        }
      }
      timer = setTimeout(() => void load(), wait);
    }

    void load();
    return () => {
      abort.abort();
      clearTimeout(timer);
    };
    // `finished` triggers one more read for the last lines.
  }, [deploymentId, live, finished, attempt, append, queryClient]);

  // WebSocket, only while there is something left to happen.
  const watch = loaded && !finished;
  useEffect(() => {
    if (!watch) return;
    const stop = watchDeployment(
      {
        deploymentId,
        afterSeq: () => lastSeq(buffer.current),
        onLines: append,
        onStatus: () => void queryClient.invalidateQueries({ queryKey: deploymentKeys.detail(deploymentId) }),
        onLive: setLive,
      },
      openSocket,
    );
    return () => {
      stop();
      setLive(false);
    };
  }, [watch, deploymentId, append, queryClient]);

  const retry = useCallback(() => setAttempt((value) => value + 1), []);
  return { lines, live, loaded, truncated, complete, error, retry };
}
