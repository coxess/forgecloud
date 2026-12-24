'use client';

import { Plus, Server as ServerIcon } from 'lucide-react';
import Link from 'next/link';
import { EmptyState } from '@/components/empty-state';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { Button } from '@/components/ui/button';
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from '@/components/ui/table';
import { useIsAdmin } from '@/features/auth/session';
import type { Server } from '@/lib/api/types';
import { formatPercent, formatRelative, percentOf } from '@/lib/format';
import { useServers } from './queries';
import { StatusBadge } from './status-badge';

export function ServerListView() {
  const servers = useServers();
  const isAdmin = useIsAdmin();
  const addButton = isAdmin ? (
    <Button asChild>
      <Link href="/servers/new">
        <Plus aria-hidden />
        Add server
      </Link>
    </Button>
  ) : null;

  return (
    <>
      <PageHeader title="Servers">{addButton}</PageHeader>
      <QueryState
        query={servers}
        isEmpty={(data) => data.pages.every((page) => page.items.length === 0)}
        empty={
          <EmptyState icon={ServerIcon} title="No servers yet" action={addButton}>
            {isAdmin
              ? 'Add a Linux host to deploy applications to it.'
              : 'An administrator needs to grant a server to one of your projects.'}
          </EmptyState>
        }
      >
        {(data) => (
          <>
            <ServerTable
              servers={data.pages.flatMap((page) => page.items)}
              now={servers.dataUpdatedAt}
            />
            {servers.hasNextPage ? (
              <Button
                type="button"
                variant="outline"
                className="mt-4"
                onClick={() => void servers.fetchNextPage()}
                disabled={servers.isFetchingNextPage}
              >
                {servers.isFetchingNextPage ? 'Loading…' : 'Load more'}
              </Button>
            ) : null}
          </>
        )}
      </QueryState>
    </>
  );
}

function ServerTable({ servers, now }: { servers: Server[]; now: number }) {
  return (
    <Table>
      <TableCaption className="sr-only">Servers and their latest resource use</TableCaption>
      <TableHeader>
        <TableRow>
          <TableHead>Name</TableHead>
          <TableHead>Status</TableHead>
          <TableHead className="hidden sm:table-cell">Address</TableHead>
          <TableHead className="hidden md:table-cell">CPU</TableHead>
          <TableHead className="hidden md:table-cell">Memory</TableHead>
          <TableHead className="hidden md:table-cell">Disk</TableHead>
          <TableHead className="hidden sm:table-cell">Last seen</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {servers.map((server) => {
          // Values from a server that stopped reporting would read as current.
          const metrics = server.status === 'online' ? server.metrics : null;
          return (
            <TableRow key={server.id}>
              <TableCell className="max-w-48 truncate font-medium">
                <Link href={`/servers/${server.id}`} className="underline-offset-4 hover:underline">
                  {server.name}
                </Link>
              </TableCell>
              <TableCell>
                <StatusBadge status={server.status} />
              </TableCell>
              <TableCell className="hidden font-mono text-xs sm:table-cell">
                {server.public_ipv4 ?? server.public_ipv6 ?? '-'}
              </TableCell>
              <TableCell className="hidden tabular-nums md:table-cell">
                {metrics ? formatPercent(metrics.cpu_percent) : '-'}
              </TableCell>
              <TableCell className="hidden tabular-nums md:table-cell">
                {metrics
                  ? formatPercent(percentOf(metrics.memory_used_bytes, metrics.memory_total_bytes))
                  : '-'}
              </TableCell>
              <TableCell className="hidden tabular-nums md:table-cell">
                {metrics
                  ? formatPercent(percentOf(metrics.disk_used_bytes, metrics.disk_total_bytes))
                  : '-'}
              </TableCell>
              <TableCell className="hidden sm:table-cell">
                {server.last_seen_at ? formatRelative(server.last_seen_at, now) : 'Never'}
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}
