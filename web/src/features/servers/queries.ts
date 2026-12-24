import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, unwrap } from '@/lib/api/client';
import { ApiError } from '@/lib/api/errors';
import type { CreateServerRequest } from '@/lib/api/types';

export const POLL_MS = 5_000;

/** Polls every 5 s, backing off when rate limited and stopping on client errors. */
export function pollInterval(query: { state: { error: Error | null } }): number | false {
  const { error } = query.state;
  if (error instanceof ApiError) {
    if (error.status === 429) return Math.max(POLL_MS, (error.retryAfterSeconds ?? 0) * 1000);
    if (error.status < 500) return false;
  }
  return POLL_MS;
}

export const serverKeys = {
  all: ['servers'] as const,
  list: ['servers', 'list'] as const,
  detail: (id: string) => ['servers', 'detail', id] as const,
};

export function useServers() {
  return useInfiniteQuery({
    queryKey: serverKeys.list,
    queryFn: ({ pageParam, signal }) =>
      unwrap(
        api.GET('/servers', {
          params: { query: pageParam ? { limit: 50, cursor: pageParam } : { limit: 50 } },
          signal,
        }),
      ),
    initialPageParam: '',
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    refetchInterval: pollInterval,
  });
}

export function useServer(serverId: string) {
  return useQuery({
    queryKey: serverKeys.detail(serverId),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/servers/{serverId}', { params: { path: { serverId } }, signal })),
    refetchInterval: pollInterval,
  });
}

export function useCreateServer() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: CreateServerRequest) => unwrap(api.POST('/servers', { body })),
    // The response holds the one-time token. Drop it as soon as the page closes.
    gcTime: 0,
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: serverKeys.all });
      void queryClient.invalidateQueries({ queryKey: ['overview'] });
    },
  });
}

export function useCreateEnrollmentToken(serverId: string) {
  return useMutation({
    mutationFn: () =>
      unwrap(
        api.POST('/servers/{serverId}/enrollment-tokens', { params: { path: { serverId } } }),
      ),
    // The response holds the one-time token. Drop it as soon as the page closes.
    gcTime: 0,
  });
}
