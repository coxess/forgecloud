'use client';

import { Rocket } from 'lucide-react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { ConfirmButton } from '@/components/confirm-button';
import { EmptyState } from '@/components/empty-state';
import { FormError } from '@/components/form-error';
import { LoadMore } from '@/components/load-more';
import { QueryState } from '@/components/query-state';
import { ToneBadge } from '@/components/tone-badge';
import { Button } from '@/components/ui/button';
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { ApplicationShell, type ApplicationContext } from '@/features/applications/application-shell';
import type { CreateDeploymentRequest } from '@/lib/api/types';
import { formatDateTime } from '@/lib/format';
import { useCreateDeployment, useDeployments } from './queries';
import { DEPLOYMENT_STATUS } from './status';

export function ApplicationDeploymentsView({ applicationId }: { applicationId: string }) {
  return (
    <ApplicationShell applicationId={applicationId}>{(context) => <History {...context} />}</ApplicationShell>
  );
}

function History({ application, developer }: ApplicationContext) {
  const deployments = useDeployments(application.id);
  const create = useCreateDeployment(application.id);
  const router = useRouter();
  const deploy = (type: CreateDeploymentRequest['type']) =>
    create.mutate({ type }, { onSuccess: (created) => router.push(`/deployments/${created.id}`) });

  return (
    <div className="grid gap-4">
      {developer ? (
        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" disabled={create.isPending} onClick={() => deploy('build')}>
            <Rocket aria-hidden />
            Deploy
          </Button>
          {application.active_deployment ? (
            <Button type="button" variant="outline" disabled={create.isPending} onClick={() => deploy('redeploy')}>
              Redeploy current image
            </Button>
          ) : null}
          {application.pending_changes ? (
            <p className="text-sm text-warning">Saved changes are not deployed yet.</p>
          ) : null}
        </div>
      ) : null}
      <FormError error={create.error} />
      <QueryState
        query={deployments}
        isEmpty={(data) => data.pages.every((page) => page.items.length === 0)}
        empty={
          <EmptyState icon={Rocket} title="No deployments yet">
            Deploy to build the branch and run it on the server.
          </EmptyState>
        }
      >
        {(data) => (
          <div>
            <Table>
              <TableCaption className="sr-only">Deployment history, newest first</TableCaption>
              <TableHeader>
                <TableRow>
                  <TableHead>Number</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead className="hidden sm:table-cell">Type</TableHead>
                  <TableHead className="hidden md:table-cell">Commit</TableHead>
                  <TableHead className="hidden sm:table-cell">Created</TableHead>
                  {developer ? (
                    <TableHead>
                      <span className="sr-only">Actions</span>
                    </TableHead>
                  ) : null}
                </TableRow>
              </TableHeader>
              <TableBody>
                {data.pages
                  .flatMap((page) => page.items)
                  .map((deployment) => (
                    <TableRow key={deployment.id}>
                      <TableCell className="font-medium">
                        <Link href={`/deployments/${deployment.id}`} className="underline-offset-4 hover:underline">
                          #{deployment.number}
                        </Link>
                        {deployment.id === application.active_deployment?.id ? (
                          <span className="ml-2 text-xs text-success">Active</span>
                        ) : null}
                      </TableCell>
                      <TableCell>
                        <ToneBadge map={DEPLOYMENT_STATUS} status={deployment.status} />
                      </TableCell>
                      <TableCell className="hidden capitalize sm:table-cell">{deployment.type}</TableCell>
                      <TableCell className="hidden font-mono text-xs md:table-cell">
                        {deployment.commit_sha?.slice(0, 7) ?? '-'}
                      </TableCell>
                      <TableCell className="hidden sm:table-cell">{formatDateTime(deployment.created_at)}</TableCell>
                      {developer ? (
                        <TableCell className="text-right">
                          {deployment.can_roll_back_to ? (
                            <ConfirmButton
                              label={`Roll back to #${deployment.number}`}
                              confirmLabel={`Confirm rollback to #${deployment.number}`}
                              disabled={create.isPending}
                              onConfirm={() =>
                                create.mutate(
                                  { type: 'rollback', source_deployment_id: deployment.id },
                                  { onSuccess: (created) => router.push(`/deployments/${created.id}`) },
                                )
                              }
                            >
                              Roll back
                            </ConfirmButton>
                          ) : null}
                        </TableCell>
                      ) : null}
                    </TableRow>
                  ))}
              </TableBody>
            </Table>
            <LoadMore query={deployments} />
          </div>
        )}
      </QueryState>
    </div>
  );
}
