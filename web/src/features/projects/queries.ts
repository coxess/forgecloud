import { useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { pollInterval } from '@/features/servers/queries';
import { api, unwrap } from '@/lib/api/client';
import type { CreateGitCredentialRequest, CreateProjectRequest, Project } from '@/lib/api/types';

export const projectKeys = {
  all: ['projects'] as const,
  list: ['projects', 'list'] as const,
  detail: (id: string) => ['projects', 'detail', id] as const,
  servers: (id: string) => ['projects', 'servers', id] as const,
  credentials: (id: string) => ['projects', 'credentials', id] as const,
};

export const canDevelop = (role: Project['role'] | undefined) => role === 'owner' || role === 'developer';

export function useProjects() {
  return useInfiniteQuery({
    queryKey: projectKeys.list,
    queryFn: ({ pageParam, signal }) =>
      unwrap(api.GET('/projects', { params: { query: pageParam ? { cursor: pageParam } : {} }, signal })),
    initialPageParam: '',
    getNextPageParam: (page) => page.next_cursor ?? undefined,
  });
}

export function useProject(projectId: string | undefined) {
  return useQuery({
    queryKey: projectKeys.detail(projectId ?? ''),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/projects/{projectId}', { params: { path: { projectId: projectId ?? '' } }, signal })),
    enabled: projectId !== undefined,
    staleTime: 60_000,
  });
}

export function useCreateProject() {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: CreateProjectRequest) => unwrap(api.POST('/projects', { body })),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: projectKeys.all }),
  });
}

export function useProjectServers(projectId: string) {
  return useQuery({
    queryKey: projectKeys.servers(projectId),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/projects/{projectId}/servers', { params: { path: { projectId } }, signal })),
    refetchInterval: pollInterval,
  });
}

export function useServerGrant(projectId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: ({ serverId, grant }: { serverId: string; grant: boolean }) => {
      const params = { path: { projectId, serverId } };
      return unwrap(
        grant
          ? api.PUT('/projects/{projectId}/servers/{serverId}', { params })
          : api.DELETE('/projects/{projectId}/servers/{serverId}', { params }),
      );
    },
    onSuccess: () => queryClient.invalidateQueries({ queryKey: projectKeys.servers(projectId) }),
  });
}

/** Only owners may list credentials. */
export function useGitCredentials(projectId: string, enabled: boolean) {
  return useQuery({
    queryKey: projectKeys.credentials(projectId),
    queryFn: ({ signal }) =>
      unwrap(api.GET('/projects/{projectId}/git-credentials', { params: { path: { projectId } }, signal })),
    enabled,
  });
}

export function useCreateGitCredential(projectId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (body: CreateGitCredentialRequest) =>
      unwrap(api.POST('/projects/{projectId}/git-credentials', { params: { path: { projectId } }, body })),
    // The request holds the Git token. Do not keep it in the cache.
    gcTime: 0,
    onSuccess: () => queryClient.invalidateQueries({ queryKey: projectKeys.credentials(projectId) }),
  });
}

export function useDeleteGitCredential(projectId: string) {
  const queryClient = useQueryClient();
  return useMutation({
    mutationFn: (credentialId: string) =>
      unwrap(
        api.DELETE('/projects/{projectId}/git-credentials/{credentialId}', {
          params: { path: { projectId, credentialId } },
        }),
      ),
    onSuccess: () => queryClient.invalidateQueries({ queryKey: projectKeys.credentials(projectId) }),
  });
}
