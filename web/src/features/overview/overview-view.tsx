'use client';

import { useQuery } from '@tanstack/react-query';
import { Plus, Server, type LucideIcon } from 'lucide-react';
import Link from 'next/link';
import { EmptyState } from '@/components/empty-state';
import { PageHeader } from '@/components/page-header';
import { LoadingState, QueryState } from '@/components/query-state';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Skeleton } from '@/components/ui/skeleton';
import { useIsAdmin } from '@/features/auth/session';
import { pollInterval } from '@/features/servers/queries';
import { SERVER_STATUS } from '@/features/servers/status-badge';
import { api, unwrap } from '@/lib/api/client';
import type { Overview } from '@/lib/api/types';

export function OverviewView() {
  const overview = useQuery({
    queryKey: ['overview'],
    queryFn: ({ signal }) => unwrap(api.GET('/overview', { signal })),
    refetchInterval: pollInterval,
  });
  const isAdmin = useIsAdmin();

  return (
    <>
      <PageHeader title="Overview" />
      <QueryState
        query={overview}
        loading={<StatSkeletons />}
        isEmpty={(data) => data.servers.total === 0}
        empty={
          <EmptyState
            icon={Server}
            title="No servers yet"
            action={
              isAdmin ? (
                <Button asChild>
                  <Link href="/servers/new">
                    <Plus aria-hidden />
                    Add server
                  </Link>
                </Button>
              ) : null
            }
          >
            {isAdmin
              ? 'Add your first Linux host to start deploying.'
              : 'An administrator needs to grant a server to one of your projects.'}
          </EmptyState>
        }
      >
        {(data) => <ServerCounts counts={data.servers} />}
      </QueryState>
    </>
  );
}

function ServerCounts({ counts }: { counts: Overview['servers'] }) {
  const statuses = ['online', 'offline', 'pending', 'revoked'] as const;
  return (
    <section aria-labelledby="servers-heading">
      <h2 id="servers-heading" className="sr-only">
        Servers
      </h2>
      <ul className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-5">
        <Stat label="Servers" value={counts.total} icon={Server} />
        {statuses.map((status) => (
          <Stat
            key={status}
            label={SERVER_STATUS[status].label}
            value={counts[status]}
            icon={SERVER_STATUS[status].icon}
            iconClassName={SERVER_STATUS[status].className}
          />
        ))}
      </ul>
      <Button asChild variant="link" className="mt-3 px-0">
        <Link href="/servers">View all servers</Link>
      </Button>
    </section>
  );
}

function Stat({
  label,
  value,
  icon: Icon,
  iconClassName,
}: {
  label: string;
  value: number;
  icon: LucideIcon;
  iconClassName?: string;
}) {
  return (
    <li>
      <Card className="h-full gap-2">
        <CardHeader>
          <CardTitle className="flex items-center gap-2 text-sm font-medium">
            <Icon aria-hidden className={`size-4 ${iconClassName ?? ''}`} />
            {label}
          </CardTitle>
        </CardHeader>
        <CardContent>
          <p className="text-3xl font-semibold tabular-nums">{value}</p>
        </CardContent>
      </Card>
    </li>
  );
}

function StatSkeletons() {
  return (
    <LoadingState>
      <div aria-hidden className="grid grid-cols-2 gap-4 sm:grid-cols-3 lg:grid-cols-5">
        {Array.from({ length: 5 }, (_, index) => (
          <Skeleton key={index} className="h-28" />
        ))}
      </div>
    </LoadingState>
  );
}
