'use client';

import { FolderGit2 } from 'lucide-react';
import Link from 'next/link';
import { useRouter } from 'next/navigation';
import type { FormEvent } from 'react';
import { EmptyState } from '@/components/empty-state';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { LoadMore } from '@/components/load-more';
import { PageHeader } from '@/components/page-header';
import { QueryState } from '@/components/query-state';
import { Button } from '@/components/ui/button';
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import { formText } from '@/lib/form';
import { useHydrated } from '@/lib/hooks';
import { useCreateProject, useProjects } from './queries';

export function ProjectListView() {
  const projects = useProjects();
  return (
    <>
      <PageHeader title="Projects" description="Projects group applications and the people who may change them." />
      <div className="grid gap-8">
        <div>
          <QueryState
            query={projects}
            isEmpty={(data) => data.pages.every((page) => page.items.length === 0)}
            empty={
              <EmptyState icon={FolderGit2} title="No projects yet">
                Create a project below to add applications.
              </EmptyState>
            }
          >
            {(data) => (
              <>
                <Table>
                  <TableCaption className="sr-only">Your projects</TableCaption>
                  <TableHeader>
                    <TableRow>
                      <TableHead>Name</TableHead>
                      <TableHead>Slug</TableHead>
                      <TableHead>Your role</TableHead>
                    </TableRow>
                  </TableHeader>
                  <TableBody>
                    {data.pages
                      .flatMap((page) => page.items)
                      .map((project) => (
                        <TableRow key={project.id}>
                          <TableCell className="max-w-48 truncate font-medium">
                            <Link href={`/projects/${project.id}`} className="underline-offset-4 hover:underline">
                              {project.name}
                            </Link>
                          </TableCell>
                          <TableCell className="font-mono text-xs">{project.slug}</TableCell>
                          <TableCell className="capitalize">{project.role}</TableCell>
                        </TableRow>
                      ))}
                  </TableBody>
                </Table>
                <LoadMore query={projects} />
              </>
            )}
          </QueryState>
        </div>
        <NewProject />
      </div>
    </>
  );
}

function NewProject() {
  const create = useCreateProject();
  const router = useRouter();
  const hydrated = useHydrated();

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    create.mutate(
      { name: formText(form, 'name'), slug: formText(form, 'slug') },
      { onSuccess: (project) => router.push(`/projects/${project.id}`) },
    );
  }

  return (
    <section aria-labelledby="new-project" className="grid max-w-md gap-4">
      <h2 id="new-project" className="text-lg font-semibold">
        New project
      </h2>
      <form method="post" onSubmit={submit} className="grid gap-4">
        <FormError error={create.error} />
        <FormField label="Name" name="name" required maxLength={100} autoComplete="off" error={fieldErrorFor(create.error, 'name')} />
        <FormField
          label="Slug"
          name="slug"
          required
          maxLength={40}
          autoComplete="off"
          autoCapitalize="none"
          spellCheck={false}
          hint="Short identifier, for example shop."
          error={fieldErrorFor(create.error, 'slug')}
        />
        <Button type="submit" className="justify-self-start" disabled={!hydrated || create.isPending}>
          {create.isPending ? 'Creating…' : 'Create project'}
        </Button>
      </form>
    </section>
  );
}
