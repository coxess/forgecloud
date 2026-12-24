'use client';

import { MutationCache, QueryCache, QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useState, type ReactNode } from 'react';
import { isRetryable, isSessionExpired } from '@/lib/api/errors';
import { loginPath } from '@/lib/redirect';

function onError(error: unknown) {
  if (!isSessionExpired(error)) return;
  const { pathname, search } = window.location;
  if (pathname === '/login' || pathname === '/setup') return;
  // A full navigation drops every cached response of the old session.
  window.location.replace(loginPath(`${pathname}${search}`));
}

function createQueryClient() {
  return new QueryClient({
    queryCache: new QueryCache({ onError }),
    mutationCache: new MutationCache({ onError }),
    defaultOptions: {
      queries: {
        // Let requests fail while offline so views can say so instead of waiting.
        networkMode: 'always',
        refetchOnReconnect: true,
        staleTime: 5_000,
        retry: (failures, error) => failures < 1 && isRetryable(error),
      },
      // A paused mutation must never run later by surprise.
      mutations: { networkMode: 'always', retry: false },
    },
  });
}

export function Providers({ children }: { children: ReactNode }) {
  const [client] = useState(createQueryClient);
  return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}
