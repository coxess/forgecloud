'use client';

import { Button } from '@/components/ui/button';

export default function RouteError({ error, reset }: { error: Error & { digest?: string }; reset: () => void }) {
  return (
    <main role="alert" className="mx-auto grid max-w-md justify-items-center gap-3 px-4 py-16 text-center">
      <h1 className="text-2xl font-semibold">Something went wrong</h1>
      <p className="text-muted-foreground">The page could not be shown.</p>
      {error.digest ? <p className="font-mono text-xs">Reference: {error.digest}</p> : null}
      <Button type="button" onClick={reset}>
        Try again
      </Button>
    </main>
  );
}
