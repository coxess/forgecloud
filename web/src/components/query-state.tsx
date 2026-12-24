'use client';

import { CircleAlert, RefreshCw, WifiOff } from 'lucide-react';
import { useState, type ReactNode } from 'react';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import { ApiError, describeError, isSessionExpired, NetworkError } from '@/lib/api/errors';
import { formatDateTime } from '@/lib/format';
import { useOnline } from '@/lib/hooks';

/** The parts of a TanStack query result that view states depend on. */
interface ViewQuery<TData> {
  data: TData | undefined;
  error: Error | null;
  errorUpdateCount: number;
  dataUpdatedAt: number;
  isFetching: boolean;
  refetch: () => unknown;
}

interface QueryStateProps<TData> {
  query: ViewQuery<TData>;
  loading?: ReactNode;
  isEmpty?: (data: TData) => boolean;
  empty?: ReactNode;
  notFound?: ReactNode;
  children: (data: TData) => ReactNode;
}

/** Renders the loading, empty, error, offline and stale states of one query. */
export function QueryState<TData>({
  query,
  loading,
  isEmpty,
  empty,
  notFound,
  children,
}: QueryStateProps<TData>) {
  const [lastError, setLastError] = useState<Error | null>(null);
  if (query.error && query.error !== lastError) setLastError(query.error);
  // TanStack clears the error while refetching a query that never succeeded.
  // Keep showing it, so polling does not flicker back to the skeleton.
  const error =
    query.error ?? (query.data === undefined && query.errorUpdateCount > 0 ? lastError : null);
  const retry = () => void query.refetch();

  if (error && isSessionExpired(error)) {
    return <LoadingState label="Redirecting to sign in" />;
  }
  if (notFound && error instanceof ApiError && (error.status === 404 || error.status === 400)) {
    return notFound;
  }
  if (query.data === undefined) {
    return error ? (
      <ErrorState error={error} onRetry={retry} retrying={query.isFetching} />
    ) : (
      <LoadingState>{loading}</LoadingState>
    );
  }
  return (
    <>
      {error ? (
        <StaleNotice
          error={error}
          updatedAt={query.dataUpdatedAt}
          onRetry={retry}
          retrying={query.isFetching}
        />
      ) : null}
      {isEmpty?.(query.data) ? empty : children(query.data)}
    </>
  );
}

export function LoadingState({ label = 'Loading', children }: { label?: string; children?: ReactNode }) {
  return (
    <div role="status" aria-busy="true">
      <span className="sr-only">{label}…</span>
      {children ?? (
        <div aria-hidden className="grid gap-3">
          <Skeleton className="h-8 w-48" />
          <Skeleton className="h-24 w-full" />
        </div>
      )}
    </div>
  );
}

interface RetryProps {
  onRetry: () => void;
  retrying: boolean;
}

function RetryButton({ onRetry, retrying }: RetryProps) {
  return (
    <Button type="button" variant="outline" size="sm" className="mt-2" onClick={onRetry} disabled={retrying}>
      <RefreshCw aria-hidden className={retrying ? 'animate-spin' : undefined} />
      {retrying ? 'Retrying' : 'Try again'}
    </Button>
  );
}

export function ErrorState({ error, onRetry, retrying }: { error: unknown } & RetryProps) {
  const online = useOnline();
  const offline = !online && error instanceof NetworkError;
  const { title, message, reference } = offline
    ? { title: 'You are offline', message: 'Reconnect to load this page.', reference: undefined }
    : describeError(error);
  const Icon = error instanceof NetworkError ? WifiOff : CircleAlert;
  return (
    <Alert variant="destructive">
      <Icon aria-hidden />
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>
        <p>{message}</p>
        {reference ? <p className="font-mono text-xs">Reference: {reference}</p> : null}
        <RetryButton onRetry={onRetry} retrying={retrying} />
      </AlertDescription>
    </Alert>
  );
}

function StaleNotice({
  error,
  updatedAt,
  onRetry,
  retrying,
}: { error: unknown; updatedAt: number } & RetryProps) {
  const { title } = describeError(error);
  return (
    <Alert role="status" className="mb-4">
      {error instanceof NetworkError ? <WifiOff aria-hidden /> : <CircleAlert aria-hidden />}
      <AlertTitle>{title}</AlertTitle>
      <AlertDescription>
        <p>Showing data from {formatDateTime(new Date(updatedAt).toISOString())}.</p>
        <RetryButton onRetry={onRetry} retrying={retrying} />
      </AlertDescription>
    </Alert>
  );
}
