import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { pollInterval } from '@/features/servers/queries';
import { api, unwrap } from '@/lib/api/client';
import type { CreateApplicationRequest, UpdateApplicationRequest, UpdateEnvVarsRequest } from '@/lib/api/types';

export const applicationKeys = {
  all: ['applications'] as const,
  list: (projectId: string) => ['applications', 'list', projectId] as const,
  detail: (id: string) => ['applications', 'detail', id] as const,
  env: (id: string) => ['applications', 'env', id] as const,
  domains: (id: string) => ['applications', 'domains', id] as const,
};

export function useApplications(projectId: string) {
  return useInfiniteQuery({
    queryKey: applicationKeys.list(projectId),
    queryFn: ({ pageParam, signal }) =>
      unwrap(
        api.GET('/projects/{projectId}/applications', {
          params: { path: { projectId }, query: pageParam ? { cursor: pageParam } : {} },
          signal,
        }),
      ),
    initialPageParam: '',
    getNextPageParam: (page) => page.next_cursor ?? undefined,
    refetchInterval: pollInterval,
  });
}

export function useApplication(applicationId: string | undefined) {
  return useQuery({
    queryKey: applicationKeys.detail(applicationId ?? ''),
    queryFn: ({ signal }) =>
      unwrap(
        api.GET('/applications/{applicationId}', {
          params: { path: { applicationId: applicationId ?? '' } },
          signal,
        }),
      ),
    enabled: applicationId !== undefined,
    refetchInterval: pollInterval,
  });
}

export function useCreateApplication(projectId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: CreateApplicationRequest) =>
      unwrap(api.POST('/projects/{projectId}/applications', { params: { path: { projectId } }, body })),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: applicationKeys.all }),
  });
}

export function useUpdateApplication(applicationId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: UpdateApplicationRequest) =>
      unwrap(api.PATCH('/applications/{applicationId}', { params: { path: { applicationId } }, body })),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: applicationKeys.all }),
  });
}

export function useDeleteApplication(applicationId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (deleteVolumes: boolean) =>
      unwrap(
        api.DELETE('/applications/{applicationId}', {
          params: { path: { applicationId }, query: { delete_volumes: deleteVolumes } },
        }),
      ),
    onSuccess: () => {
      queryClient.removeQueries({ queryKey: applicationKeys.detail(applicationId) });
      return queryClient.invalidateQueries({ queryKey: applicationKeys.all });
    },
  });
}

export function useEnvVars(applicationId: string, enabled: boolean) {
  return useQuery({
    queryKey: applicationKeys.env(applicationId),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/applications/{applicationId}/env', { params: { path: { applicationId } }, signal })),
    enabled,
  });
}

export function useUpdateEnvVars(applicationId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: UpdateEnvVarsRequest) =>
      unwrap(api.PATCH('/applications/{applicationId}/env', { params: { path: { applicationId } }, body })),
    // The request may hold secret values.
    gcTime: 0,
    onSuccess: (list) => {
      queryClient.setQueryData(applicationKeys.env(applicationId), list);
      return queryClient.invalidateQueries({ queryKey: applicationKeys.detail(applicationId) });
    },
  });
}

export function useDomains(applicationId: string) {
  return useQuery({
    queryKey: applicationKeys.domains(applicationId),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/applications/{applicationId}/domains', { params: { path: { applicationId } }, signal })),
    refetchInterval: pollInterval,
  });
}

export function useDomainActions(applicationId: string) {
  const queryClient = useQueryClient();
  const onSettled = () => queryClient.invalidateQueries({ queryKey: applicationKeys.domains(applicationId) });
  return {
    add: useMutation({
      mutationFn: (hostname: string) =>
        unwrap(
          api.POST('/applications/{applicationId}/domains', {
            params: { path: { applicationId } },
            body: { hostname },
          }),
        ),
      onSettled,
    }),
    check: useMutation({
      mutationFn: (domainId: string) =>
        unwrap(api.POST('/domains/{domainId}/check', { params: { path: { domainId } } })),
      onSettled,
    }),
    remove: useMutation({
      mutationFn: (domainId: string) =>
        unwrap(api.DELETE('/domains/{domainId}', { params: { path: { domainId } } })),
      onSettled,
    }),
  };
}
