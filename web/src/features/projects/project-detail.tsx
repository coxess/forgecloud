'use client';

import { AppWindow, Plus } from 'lucide-react';
import Link from 'next/link';
import type { FormEvent } from 'react';
import { Breadcrumb } from '@/components/breadcrumb';
import { ConfirmButton } from '@/components/confirm-button';
import { EmptyState } from '@/components/empty-state';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { LoadMore } from '@/components/load-more';
import { NotFoundState } from '@/components/not-found-state';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { SelectField } from '@/components/select-field';
import { ToneBadge } from '@/components/tone-badge';
import { Button } from '@/components/ui/button';
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { APPLICATION_STATUS } from '@/features/applications/status';
import { useApplications } from '@/features/applications/queries';
import { useIsAdmin } from '@/features/auth/session';
import { useServers } from '@/features/servers/queries';
import { StatusBadge } from '@/features/servers/status-badge';
import type { Project } from '@/lib/api/types';
import { formText } from '@/lib/form';
import { useHydrated } from '@/lib/hooks';
import {
  canDevelop,
  useCreateGitCredential,
  useDeleteGitCredential,
  useGitCredentials,
  useProject,
  useProjectServers,
  useServerGrant,
} from './queries';

export function ProjectDetailView({ projectId }: { projectId: string }) {
  const project = useProject(projectId);
  return (
    <QueryState
      key={projectId}
      query={project}
      notFound={<NotFoundState what="Project" href="/projects" back="Back to projects" />}
    >
      {(data) => <ProjectDetail project={data} />}
    </QueryState>
  );
}

function ProjectDetail({ project }: { project: Project }) {
  return (
    <>
      <Breadcrumb items={[{ href: '/projects', label: 'Projects' }]} />
      <PageHeader title={project.name} description={`Your role: ${project.role}.`}>
        {canDevelop(project.role) ? (
          <Button asChild>
            <Link href={`/projects/${project.id}/applications/new`}>
              <Plus aria-hidden />
              New application
            </Link>
          </Button>
        ) : null}
      </PageHeader>
      <div className="grid gap-8">
        <Applications projectId={project.id} />
        <Servers projectId={project.id} />
        {project.role === 'owner' ? <Credentials projectId={project.id} /> : null}
      </div>
    </>
  );
}

function Applications({ projectId }: { projectId: string }) {
  const applications = useApplications(projectId);
  return (
    <section aria-labelledby="applications" className="grid gap-3">
      <h2 id="applications" className="text-lg font-semibold">
        Applications
      </h2>
      <QueryState
        query={applications}
        isEmpty={(data) => data.pages.every((page) => page.items.length === 0)}
        empty={
          <EmptyState icon={AppWindow} title="No applications yet">
            An application is one Git repository built from a Dockerfile.
          </EmptyState>
        }
      >
        {(data) => (
          <div>
            <Table>
              <TableCaption className="sr-only">Applications in this project</TableCaption>
              <TableHeader>
                <TableRow>
                  <TableHead>Name</TableHead>
                  <TableHead>Status</TableHead>
                  <TableHead className="hidden sm:table-cell">Branch</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {data.pages
                  .flatMap((page) => page.items)
                  .map((application) => (
                    <TableRow key={application.id}>
                      <TableCell className="max-w-48 truncate font-medium">
                        <Link href={`/applications/${application.id}`} className="underline-offset-4 hover:underline">
                          {application.name}
                        </Link>
                      </TableCell>
                      <TableCell>
                        <ToneBadge map={APPLICATION_STATUS} status={application.status} />
                      </TableCell>
                      <TableCell className="hidden font-mono text-xs sm:table-cell">{application.git_branch}</TableCell>
                    </TableRow>
                  ))}
              </TableBody>
            </Table>
            <LoadMore query={applications} />
          </div>
        )}
      </QueryState>
    </section>
  );
}

function Servers({ projectId }: { projectId: string }) {
  const servers = useProjectServers(projectId);
  const grant = useServerGrant(projectId);
  const isAdmin = useIsAdmin();
  return (
    <section aria-labelledby="project-servers" className="grid gap-3">
      <h2 id="project-servers" className="text-lg font-semibold">
        Servers
      </h2>
      <FormError error={grant.error} />
      <QueryState
        query={servers}
        isEmpty={(data) => data.items.length === 0}
        empty={<p className="text-sm text-muted-foreground">No server has been granted to this project.</p>}
      >
        {(data) => (
          <ul className="divide-y rounded-lg border">
            {data.items.map((server) => (
              <li key={server.id} className="flex flex-wrap items-center gap-3 px-4 py-2 text-sm">
                <span className="font-medium">{server.name}</span>
                <StatusBadge status={server.status} />
                <span className="font-mono text-xs text-muted-foreground">
                  {server.public_ipv4 ?? server.public_ipv6}
                </span>
                {isAdmin ? (
                  <span className="ml-auto">
                    <ConfirmButton
                      label={`Withdraw ${server.name}`}
                      confirmLabel="Withdraw"
                      disabled={grant.isPending}
                      onConfirm={() => grant.mutate({ serverId: server.id, grant: false })}
                    >
                      Withdraw
                    </ConfirmButton>
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </QueryState>
      {isAdmin ? (
        <GrantServer
          granted={new Set(servers.data?.items.map((server) => server.id))}
          pending={grant.isPending}
          onGrant={(serverId) => grant.mutate({ serverId, grant: true })}
        />
      ) : null}
    </section>
  );
}

function GrantServer({
  granted,
  pending,
  onGrant,
}: {
  granted: Set<string>;
  pending: boolean;
  onGrant: (serverId: string) => void;
}) {
  const servers = useServers();
  const available = (servers.data?.pages.flatMap((page) => page.items) ?? []).filter(
    (server) => !granted.has(server.id) && server.status !== 'revoked',
  );
  if (available.length === 0 && !servers.hasNextPage) return null;

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const serverId = formText(new FormData(event.currentTarget), 'server_id');
    if (serverId) onGrant(serverId);
  }

  return (
    <form method="post" onSubmit={submit} className="flex max-w-md flex-wrap items-end gap-2">
      <div className="min-w-48 flex-1">
        <SelectField label="Grant a server" name="server_id" required>
          {available.map((server) => (
            <option key={server.id} value={server.id}>
              {server.name}
            </option>
          ))}
        </SelectField>
      </div>
      <Button type="submit" variant="outline" disabled={pending || available.length === 0}>
        Grant
      </Button>
      <LoadMore query={servers} />
    </form>
  );
}

function Credentials({ projectId }: { projectId: string }) {
  const credentials = useGitCredentials(projectId, true);
  const create = useCreateGitCredential(projectId);
  const remove = useDeleteGitCredential(projectId);
  const hydrated = useHydrated();

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    create.mutate(
      {
        name: formText(form, 'name'),
        host: formText(form, 'host'),
        username: formText(form, 'username'),
        token: formText(form, 'token'),
      },
      { onSuccess: () => element.reset() },
    );
  }

  return (
    <section aria-labelledby="credentials" className="grid gap-3">
      <h2 id="credentials" className="text-lg font-semibold">
        Git credentials
      </h2>
      <FormError error={remove.error} />
      <QueryState
        query={credentials}
        isEmpty={(data) => data.items.length === 0}
        empty={<p className="text-sm text-muted-foreground">None. Public repositories need no credential.</p>}
      >
        {(data) => (
          <ul className="divide-y rounded-lg border">
            {data.items.map((credential) => (
              <li key={credential.id} className="flex flex-wrap items-center gap-3 px-4 py-2 text-sm">
                <span className="font-medium">{credential.name}</span>
                <span className="font-mono text-xs break-all text-muted-foreground">
                  {credential.username}@{credential.host}
                </span>
                <span className="ml-auto">
                  <ConfirmButton
                    label={`Delete ${credential.name}`}
                    confirmLabel="Delete"
                    disabled={remove.isPending}
                    onConfirm={() => remove.mutate(credential.id)}
                  >
                    Delete
                  </ConfirmButton>
                </span>
              </li>
            ))}
          </ul>
        )}
      </QueryState>
      <form method="post" onSubmit={submit} className="grid max-w-md gap-3">
        <h3 className="font-medium">Add a credential</h3>
        <FormError error={create.error} />
        <FormField label="Name" name="name" required maxLength={100} autoComplete="off" error={fieldErrorFor(create.error, 'name')} />
        <FormField label="Host" name="host" required maxLength={253} autoComplete="off" autoCapitalize="none" placeholder="github.com" error={fieldErrorFor(create.error, 'host')} />
        <FormField label="Username" name="username" required maxLength={100} autoComplete="off" autoCapitalize="none" error={fieldErrorFor(create.error, 'username')} />
        <FormField label="Access token" name="token" type="password" required maxLength={4096} autoComplete="new-password" hint="Stored encrypted and never shown again." error={fieldErrorFor(create.error, 'token')} />
        <Button type="submit" className="justify-self-start" disabled={!hydrated || create.isPending}>
          {create.isPending ? 'Adding…' : 'Add credential'}
        </Button>
      </form>
    </section>
  );
}
