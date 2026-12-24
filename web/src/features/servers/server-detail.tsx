'use client';

import { Activity, Ban, Clock, Route, SearchX, TriangleAlert, WifiOff } from 'lucide-react';
import Link from 'next/link';
import type { ReactNode } from 'react';
import { EmptyState } from '@/components/empty-state';
import { FormError } from '@/components/form-error';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { useIsAdmin } from '@/features/auth/session';
import type { Server } from '@/lib/api/types';
import { formatDateTime, formatRelative } from '@/lib/format';
import { EnrollmentPanel } from './enrollment-panel';
import { MetricCards } from './metrics';
import { useCreateEnrollmentToken, useServer } from './queries';
import { StatusBadge } from './status-badge';

export function ServerDetailView({ serverId }: { serverId: string }) {
  const server = useServer(serverId);
  return (
    <QueryState
      key={serverId}
      query={server}
      notFound={
        <EmptyState
          icon={SearchX}
          title="Server not found"
          action={
            <Button asChild variant="outline">
              <Link href="/servers">Back to servers</Link>
            </Button>
          }
        >
          It does not exist or you do not have access to it.
        </EmptyState>
      }
    >
      {(data) => <ServerDetail server={data} updatedAt={server.dataUpdatedAt} />}
    </QueryState>
  );
}

function ServerDetail({ server, updatedAt }: { server: Server; updatedAt: number }) {
  const isAdmin = useIsAdmin();
  const enroll = useCreateEnrollmentToken(server.id);
  const canEnroll = isAdmin && (server.status === 'pending' || server.status === 'offline');

  return (
    <>
      <nav aria-label="Breadcrumb" className="mb-2 text-sm">
        <Link href="/servers" className="text-muted-foreground underline-offset-4 hover:underline">
          Servers
        </Link>
        <span aria-hidden className="text-muted-foreground">
          {' / '}
        </span>
      </nav>
      <PageHeader
        title={server.name}
        description={`Updates every 5 seconds. Last updated ${formatDateTime(new Date(updatedAt).toISOString())}.`}
      >
        {/* Announce status changes only, not every poll. */}
        <span role="status">
          <StatusBadge status={server.status} />
        </span>
      </PageHeader>

      <div className="grid gap-6">
        <StatusNotice server={server} now={updatedAt} />

        {enroll.data ? (
          <EnrollmentPanel
            enrollment={enroll.data}
            status={server.status}
            onRegenerate={() => enroll.mutate()}
            regenerating={enroll.isPending}
            regenerateError={enroll.error}
          />
        ) : canEnroll ? (
          <div className="grid justify-items-start gap-2">
            <FormError error={enroll.error} />
            <Button type="button" onClick={() => enroll.mutate()} disabled={enroll.isPending}>
              Get a new install command
            </Button>
            <p className="text-sm text-muted-foreground">
              This replaces any unused token for this server.
            </p>
          </div>
        ) : null}

        <section aria-labelledby="metrics-heading" className="grid gap-3">
          <h2 id="metrics-heading" className="text-lg font-semibold">
            Resource use
          </h2>
          {server.metrics ? (
            <>
              <p className="text-sm text-muted-foreground">
                {server.status === 'online' ? 'Sampled ' : 'Last sample, '}
                {formatRelative(server.metrics.sampled_at, updatedAt)} (
                {formatDateTime(server.metrics.sampled_at)}).
              </p>
              <MetricCards metrics={server.metrics} />
            </>
          ) : (
            <EmptyState icon={Activity} title="No metrics yet">
              CPU, memory and disk use appear after the agent connects.
            </EmptyState>
          )}
        </section>

        <Card>
          <CardHeader>
            <CardTitle>
              <h2>Details</h2>
            </CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="grid gap-x-8 gap-y-4 sm:grid-cols-2 lg:grid-cols-3">
              <Detail term="Public IPv4" value={server.public_ipv4} mono />
              <Detail term="Public IPv6" value={server.public_ipv6} mono />
              <Detail
                term="Agent version"
                value={
                  server.agent_version ? (
                    <>
                      {server.agent_version}
                      {server.agent_outdated ? (
                        <span className="ml-2 inline-flex items-center gap-1 text-warning">
                          <TriangleAlert aria-hidden className="size-4" />
                          Outdated
                        </span>
                      ) : null}
                    </>
                  ) : null
                }
              />
              <Detail
                term="Last seen"
                value={server.last_seen_at ? formatDateTime(server.last_seen_at) : null}
              />
              <Detail term="Registered" value={formatDateTime(server.created_at)} />
              <Detail
                term="Routes"
                value={
                  <span className="inline-flex items-center gap-1.5">
                    {server.routes_in_sync ? (
                      <Route aria-hidden className="size-4 text-success" />
                    ) : (
                      <TriangleAlert aria-hidden className="size-4 text-warning" />
                    )}
                    {server.routes_in_sync ? 'In sync' : 'Out of sync'}
                  </span>
                }
              />
            </dl>
          </CardContent>
        </Card>
      </div>
    </>
  );
}

function Detail({ term, value, mono }: { term: string; value: ReactNode; mono?: boolean }) {
  return (
    <div>
      <dt className="text-sm text-muted-foreground">{term}</dt>
      <dd className={mono ? 'font-mono text-sm break-all' : 'text-sm'}>{value ?? 'Not set'}</dd>
    </div>
  );
}

function StatusNotice({ server, now }: { server: Server; now: number }) {
  switch (server.status) {
    case 'pending':
      return (
        <Alert role="note">
          <Clock aria-hidden />
          <AlertTitle>Waiting for the agent</AlertTitle>
          <AlertDescription>
            Run the install command on the server. This page updates when it connects.
          </AlertDescription>
        </Alert>
      );
    case 'offline':
      return (
        <Alert role="note">
          <WifiOff aria-hidden />
          <AlertTitle>The server is offline</AlertTitle>
          <AlertDescription>
            {server.last_seen_at
              ? `The agent last reported ${formatRelative(server.last_seen_at, now)}. `
              : null}
            Applications keep running while the agent is disconnected.
          </AlertDescription>
        </Alert>
      );
    case 'revoked':
      return (
        <Alert role="note">
          <Ban aria-hidden />
          <AlertTitle>Identity revoked</AlertTitle>
          <AlertDescription>
            This agent can no longer connect. Rotate any secrets that were used on the server.
          </AlertDescription>
        </Alert>
      );
    default:
      return null;
  }
}
