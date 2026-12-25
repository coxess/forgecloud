import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useRef } from 'react';
import { applicationKeys } from '@/features/applications/queries';
import { pollInterval } from '@/features/servers/queries';
import { api, unwrap } from '@/lib/api/client';
import { NetworkError } from '@/lib/api/errors';
import type { CreateDeploymentRequest } from '@/lib/api/types';
import { isFinished } from './status';

export const deploymentKeys = {
  list: (applicationId: string) => ['deployments', 'list', applicationId] as const,
  detail: (id: string) => ['deployments', 'detail', id] as const,
};

export function useDeployments(applicationId: string) {
  return useInfiniteQuery({
    queryKey: deploymentKeys.list(applicationId),
    queryFn: ({ pageParam, signal }) =>
      unwrap(
        api.GET('/applications/{applicationId}/deployments', {
          params: { path: { applicationId }, query: pageParam ? { limit: 20, cursor: pageParam } : { limit: 20 } },
          signal,
        }),
      ),
    initialPageParam: '',
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    refetchInterval: pollInterval,
  });
}

/** Polls until the deployment finishes. Slower while the WebSocket pushes changes. */
export function useDeployment(deploymentId: string, live: boolean) {
  return useQuery({
    queryKey: deploymentKeys.detail(deploymentId),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/deployments/{deploymentId}', { params: { path: { deploymentId } }, signal })),
    refetchInterval: (query) => {
      const status = query.state.data?.status;
      if (status && isFinished(status)) return false;
      const interval = pollInterval(query);
      return live && interval !== false ? Math.max(interval, 30_000) : interval;
    },
  });
}

/** Works over plain HTTP too, unlike randomUUID. */
function idempotencyKey(): string {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, '0')).join('');
}

export function useCreateDeployment(applicationId: string) {
  const queryClient = useQueryClient();
  // Reused while the outcome is unknown, so a retry cannot deploy twice.
  const pending = useRef<{ body: string; key: string } | null>(null);
  return useMutation({
    mutationFn: async (body: CreateDeploymentRequest) => {
      const serialized = JSON.stringify(body);
      if (pending.current?.body !== serialized) pending.current = { body: serialized, key: idempotencyKey() };
      try {
        const deployment = await unwrap(
          api.POST('/applications/{applicationId}/deployments', {
            params: { path: { applicationId }, header: { 'Idempotency-Key': pending.current.key } },
            body,
          }),
        );
        pending.current = null;
        return deployment;
      } catch (error) {
        if (!(error instanceof NetworkError)) pending.current = null;
        throw error;
      }
    },
    onSuccess: (deployment) => {
      queryClient.setQueryData(deploymentKeys.detail(deployment.id), deployment);
      void queryClient.invalidateQueries({ queryKey: deploymentKeys.list(applicationId) });
      void queryClient.invalidateQueries({ queryKey: applicationKeys.all });
    },
  });
}

export function useCancelDeployment(deploymentId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: () =>
      unwrap(api.POST('/deployments/{deploymentId}/cancel', { params: { path: { deploymentId } } })),
    onSettled: () => queryClient.invalidateQueries({ queryKey: deploymentKeys.detail(deploymentId) }),
  });
}
