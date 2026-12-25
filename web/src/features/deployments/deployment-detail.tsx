'use client';

import { CircleAlert, Clock } from 'lucide-react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { useEffect, useState, type ReactNode } from 'react';
import { Breadcrumb } from '@/components/breadcrumb';
import { ConfirmButton } from '@/components/confirm-button';
import { FormError } from '@/components/form-error';
import { NotFoundState } from '@/components/not-found-state';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { ToneBadge } from '@/components/tone-badge';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { useApplication } from '@/features/applications/queries';
import { canDevelop, useProject } from '@/features/projects/queries';
import type { Deployment } from '@/lib/api/types';
import { formatDateTime } from '@/lib/format';
import { LogView } from './log-view';
import { useCancelDeployment, useCreateDeployment, useDeployment } from './queries';
import { DEPLOYMENT_STATUS, isCancellable, isFinished } from './status';
import { useDeploymentFeed } from './use-deployment-feed';

export function DeploymentDetailView({ deploymentId }: { deploymentId: string }) {
  return <DeploymentLoader key={deploymentId} deploymentId={deploymentId} />;
}

function DeploymentLoader({ deploymentId }: { deploymentId: string }) {
  const [live, setLive] = useState(false);
  const deployment = useDeployment(deploymentId, live);
  return (
    <QueryState
      query={deployment}
      notFound={<NotFoundState what="Deployment" href="/projects" back="Back to projects" />}
    >
      {(data) => <Detail deployment={data} onLive={setLive} />}
    </QueryState>
  );
}

function Detail({ deployment, onLive }: { deployment: Deployment; onLive: (live: boolean) => void }) {
  const finished = isFinished(deployment.status);
  const feed = useDeploymentFeed(deployment.id, finished);
  // Lets the status query slow down while the socket is connected.
  useEffect(() => onLive(feed.live), [feed.live, onLive]);

  const application = useApplication(deployment.application_id);
  const project = useProject(application.data?.project_id);
  const developer = canDevelop(project.data?.role);
  const cancel = useCancelDeployment(deployment.id);
  const create = useCreateDeployment(deployment.application_id);
  const router = useRouter();

  return (
    <>
      <Breadcrumb
        items={[
          { href: '/projects', label: 'Projects' },
          { href: `/applications/${deployment.application_id}`, label: application.data?.name ?? 'Application' },
        ]}
      />
      <PageHeader title={`Deployment #${deployment.number}`}>
        <span role="status">
          <ToneBadge map={DEPLOYMENT_STATUS} status={deployment.status} />
        </span>
        {developer && isCancellable(deployment.status) ? (
          <ConfirmButton confirmLabel="Cancel deployment" disabled={cancel.isPending} onConfirm={() => cancel.mutate()}>
            Cancel…
          </ConfirmButton>
        ) : null}
        {developer && deployment.can_roll_back_to ? (
          <ConfirmButton
            confirmLabel={`Roll back to #${deployment.number}`}
            disabled={create.isPending}
            onConfirm={() =>
              create.mutate(
                { type: 'rollback', source_deployment_id: deployment.id },
                { onSuccess: (created) => router.push(`/deployments/${created.id}`) },
              )
            }
          >
            Roll back…
          </ConfirmButton>
        ) : null}
      </PageHeader>

      <div className="grid gap-6">
        <FormError error={cancel.error ?? create.error} />
        {deployment.status === 'queued' && !deployment.server_online ? (
          <Alert role="note">
            <Clock aria-hidden />
            <AlertTitle>The server is offline</AlertTitle>
            <AlertDescription>The deployment waits up to 1 hour for it to reconnect.</AlertDescription>
          </Alert>
        ) : null}
        {deployment.error ? (
          <Alert variant="destructive">
            <CircleAlert aria-hidden />
            <AlertTitle>Failed{deployment.error.phase ? ` while ${deployment.error.phase}` : ''}</AlertTitle>
            <AlertDescription>
              <p className="break-words">{deployment.error.message}</p>
              <p className="font-mono text-xs">{deployment.error.code}</p>
            </AlertDescription>
          </Alert>
        ) : null}
        <dl className="grid gap-x-8 gap-y-4 text-sm sm:grid-cols-2 lg:grid-cols-3">
          <Item term="Type" value={<span className="capitalize">{deployment.type}</span>} />
          <Item term="Branch" value={deployment.git_branch} />
          <Item term="Commit" value={deployment.commit_sha?.slice(0, 12) ?? 'Not resolved yet'} />
          <Item term="Triggered by" value={deployment.triggered_by.display_name} />
          <Item term="Created" value={formatDateTime(deployment.created_at)} />
          <Item term="Started" value={deployment.started_at ? formatDateTime(deployment.started_at) : 'Not yet'} />
          <Item term="Finished" value={deployment.finished_at ? formatDateTime(deployment.finished_at) : 'Not yet'} />
          {deployment.source_deployment_id ? (
            <Item
              term="Source"
              value={
                <Link href={`/deployments/${deployment.source_deployment_id}`} className="underline underline-offset-4">
                  Source deployment
                </Link>
              }
            />
          ) : null}
        </dl>
        <LogView feed={feed} finished={finished} />
      </div>
    </>
  );
}

function Item({ term, value }: { term: string; value: ReactNode }) {
  return (
    <div>
      <dt className="text-muted-foreground">{term}</dt>
      <dd className="break-all">{value}</dd>
    </div>
  );
}
