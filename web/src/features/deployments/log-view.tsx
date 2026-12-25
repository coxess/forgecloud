'use client';

import { useEffect, useRef } from 'react';
import { ErrorState, LoadingState } from '@/components/query-state';
import { stripAnsi } from './log-buffer';
import type { useDeploymentFeed } from './use-deployment-feed';

// Keeps the page responsive on very long builds.
const RENDERED_LINES = 5_000;

export function LogView({ feed, finished }: { feed: ReturnType<typeof useDeploymentFeed>; finished: boolean }) {
  const box = useRef<HTMLDivElement>(null);
  // Follow new output unless the reader has scrolled up.
  const follow = useRef(true);
  useEffect(() => {
    const element = box.current;
    if (element && follow.current) element.scrollTop = element.scrollHeight;
  }, [feed.lines]);

  const hidden = Math.max(0, feed.lines.length - RENDERED_LINES);

  return (
    <section aria-labelledby="logs" className="grid min-w-0 gap-3">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 id="logs" className="text-lg font-semibold">
          Logs
        </h2>
        <p role="status" className="text-sm text-muted-foreground">
          {finished ? '' : feed.live ? 'Live' : 'Checking for new lines every few seconds'}
        </p>
      </div>
      {feed.error ? <ErrorState error={feed.error} onRetry={feed.retry} retrying={false} /> : null}
      {feed.truncated ? (
        <p className="text-sm text-warning">The log was truncated because it exceeded the size limit.</p>
      ) : null}
      {hidden > 0 ? (
        <p className="text-sm text-muted-foreground">
          Showing the last {RENDERED_LINES} lines. {hidden} earlier lines are hidden.
        </p>
      ) : null}
      {feed.lines.length > 0 ? (
        <div
          ref={box}
          tabIndex={0}
          role="log"
          aria-label="Deployment log"
          // Screen readers would otherwise read every build line aloud.
          aria-live="off"
          onScroll={(event) => {
            const { scrollTop, scrollHeight, clientHeight } = event.currentTarget;
            follow.current = scrollHeight - scrollTop - clientHeight < 40;
          }}
          className="max-h-[32rem] overflow-auto rounded-lg border bg-muted p-3 font-mono text-xs"
        >
          {feed.lines.slice(hidden).map((line) => (
            <div key={line.seq} className={`break-all whitespace-pre-wrap ${line.stream === 'system' ? 'font-semibold' : ''}`}>
              {stripAnsi(line.content)}
            </div>
          ))}
        </div>
      ) : feed.loaded ? (
        <p className="text-sm text-muted-foreground">
          {feed.complete || finished ? 'No log lines were recorded.' : 'No output yet.'}
        </p>
      ) : feed.error ? null : (
        <LoadingState label="Loading logs" />
      )}
    </section>
  );
}
