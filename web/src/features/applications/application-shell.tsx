'use client';

import type { Route } from 'next';
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import type { ReactNode } from 'react';
import { Breadcrumb } from '@/components/breadcrumb';
import { NotFoundState } from '@/components/not-found-state';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { ToneBadge } from '@/components/tone-badge';
import { canDevelop, useProject } from '@/features/projects/queries';
import type { Application, Project } from '@/lib/api/types';
import { LifecycleControls } from './lifecycle-controls';
import { useApplication } from './queries';
import { APPLICATION_STATUS } from './status';

export interface ApplicationContext {
  application: Application;
  role: Project['role'] | undefined;
  developer: boolean;
}

/** Header and section navigation shared by the application pages. */
export function ApplicationShell({
  applicationId,
  children,
}: {
  applicationId: string;
  children: (context: ApplicationContext) => ReactNode;
}) {
  const application = useApplication(applicationId);
  const project = useProject(application.data?.project_id);
  const pathname = usePathname();
  const base = `/applications/${applicationId}` as const;
  const developer = canDevelop(project.data?.role);
  const sections: Array<{ href: Route; label: string }> = [
    { href: base as Route, label: 'Deployments' },
    { href: `${base}/domains` as Route, label: 'Domains' },
    ...(developer ? [{ href: `${base}/env` as Route, label: 'Variables' }] : []),
    { href: `${base}/volumes` as Route, label: 'Volumes' },
    { href: `${base}/settings` as Route, label: 'Settings' },
  ];

  return (
    <QueryState
      key={applicationId}
      query={application}
      notFound={<NotFoundState what="Application" href="/projects" back="Back to projects" />}
    >
      {(data) => (
        <>
          <Breadcrumb
            items={[
              { href: '/projects', label: 'Projects' },
              { href: `/projects/${data.project_id}` as Route, label: project.data?.name ?? 'Project' },
            ]}
          />
          <PageHeader title={data.name} description={<span className="break-all">{data.git_url}</span>}>
            <span role="status">
              <ToneBadge map={APPLICATION_STATUS} status={data.status} />
            </span>
          </PageHeader>
          <LifecycleControls application={data} developer={developer} />
          <nav aria-label="Application" className="mb-6 border-b pb-2">
            <ul className="flex flex-wrap gap-1">
              {sections.map(({ href, label }) => (
                <li key={href}>
                  <Link
                    href={href}
                    aria-current={pathname === href ? 'page' : undefined}
                    className="rounded-md px-3 py-1.5 text-sm text-muted-foreground hover:bg-accent aria-[current=page]:bg-accent aria-[current=page]:font-medium aria-[current=page]:text-accent-foreground"
                  >
                    {label}
                  </Link>
                </li>
              ))}
            </ul>
          </nav>
          {children({ application: data, role: project.data?.role, developer })}
        </>
      )}
    </QueryState>
  );
}
