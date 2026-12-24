'use client';

import { WifiOff } from 'lucide-react';
import { useOnline } from '@/lib/hooks';

export function OfflineBanner() {
  const online = useOnline();
  // The live region stays mounted so screen readers announce the change.
  return (
    <div role="status">
      {online ? null : (
        <p className="flex items-center justify-center gap-2 border-b bg-muted px-4 py-2 text-sm font-medium">
          <WifiOff aria-hidden className="size-4 shrink-0" />
          You are offline. Updates resume when the connection returns.
        </p>
      )}
    </div>
  );
}
