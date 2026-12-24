'use client';

import type { ReactNode } from 'react';
import { QueryState } from '@/components/query-state';
import { useSession } from './session';

/**
 * Shows the dashboard only to signed-in users. The API is the authority, this
 * only decides what to render. A 401 anywhere redirects to /login.
 */
export function SessionGuard({ children }: { children: ReactNode }) {
  const session = useSession();
  if (session.data) return children;
  return (
    <main className="mx-auto max-w-md px-4 py-10">
      <QueryState query={session}>{() => null}</QueryState>
    </main>
  );
}
