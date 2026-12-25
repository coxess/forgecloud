'use client';

import { Server } from 'lucide-react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import { Breadcrumb } from '@/components/breadcrumb';
import { EmptyState } from '@/components/empty-state';
import { NotFoundState } from '@/components/not-found-state';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { Button } from '@/components/ui/button';
import { useGitCredentials, useProject, useProjectServers } from '@/features/projects/queries';
import { formText } from '@/lib/form';
import { ApplicationForm } from './application-form';
import { useCreateApplication } from './queries';

export function NewApplicationView({ projectId }: { projectId: string }) {
  const project = useProject(projectId);
  const servers = useProjectServers(projectId);
  const credentials = useGitCredentials(projectId, project.data?.role === 'owner');
  const create = useCreateApplication(projectId);
  const router = useRouter();

  return (
    <>
      <Breadcrumb
        items={[
          { href: '/projects', label: 'Projects' },
          { href: `/projects/${projectId}`, label: project.data?.name ?? 'Project' },
        ]}
      />
      <PageHeader title="New application" />
      <QueryState
        query={servers}
        notFound={<NotFoundState what="Project" href="/projects" back="Back to projects" />}
        isEmpty={(data) => data.items.every((server) => server.status === 'revoked')}
        empty={
          <EmptyState icon={Server} title="No server available">
            An administrator needs to grant a server to this project first.
          </EmptyState>
        }
      >
        {(data) => (
          <ApplicationForm
            servers={data.items.filter((server) => server.status !== 'revoked')}
            credentials={credentials.data?.items}
            error={create.error}
            pending={create.isPending}
            submitLabel="Create application"
            onSubmit={(settings, form) =>
              create.mutate(
                { ...settings, slug: formText(form, 'slug'), server_id: formText(form, 'server_id') },
                { onSuccess: (application) => router.push(`/applications/${application.id}`) },
              )
            }
          >
            <Button asChild variant="ghost">
              <Link href={`/projects/${projectId}`}>Cancel</Link>
            </Button>
          </ApplicationForm>
        )}
      </QueryState>
    </>
  );
}
