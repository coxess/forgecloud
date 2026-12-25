import { SearchX } from 'lucide-react';
import type { Route } from 'next';
import Link from 'next/link';
import { EmptyState } from '@/components/empty-state';
import { Button } from '@/components/ui/button';

export function NotFoundState<T extends string>({ what, href, back }: { what: string; href: Route<T>; back: string }) {
  return (
    <EmptyState
      icon={SearchX}
      title={`${what} not found`}
      action={
        <Button asChild variant="outline">
          <Link href={href}>{back}</Link>
        </Button>
      }
    >
      It does not exist or you do not have access to it.
    </EmptyState>
  );
}
