import type { ReactNode } from 'react';
import { AppShell } from '@/components/app-shell';
import { SessionGuard } from '@/features/auth/session-guard';

export default function DashboardLayout({ children }: { children: ReactNode }) {
  return (
    <SessionGuard>
      <AppShell>{children}</AppShell>
    </SessionGuard>
  );
}
