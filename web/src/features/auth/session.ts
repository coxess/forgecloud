import { useQuery } from '@tanstack/react-query';
import { api, unwrap } from '@/lib/api/client';

export const sessionKey = ['session'] as const;

export function useSession() {
  return useQuery({
    queryKey: sessionKey,
    queryFn: ({ signal }) => unwrap(api.GET('/auth/me', { signal })),
    staleTime: 60_000,
  });
}

export function useIsAdmin(): boolean {
  return useSession().data?.user.instance_role === 'admin';
}
