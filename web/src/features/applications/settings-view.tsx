'use client';

import { useRouter } from 'next/navigation';
import { useState } from 'react';
import { ConfirmButton } from '@/components/confirm-button';
import { FormError } from '@/components/form-error';
import { useGitCredentials } from '@/features/projects/queries';
import { ApplicationForm } from './application-form';
import { ApplicationShell, type ApplicationContext } from './application-shell';
import { useDeleteApplication, useUpdateApplication } from './queries';

export function SettingsView({ applicationId }: { applicationId: string }) {
  return (
    <ApplicationShell applicationId={applicationId}>
      {(context) => <Settings {...context} />}
    </ApplicationShell>
  );
}

function Settings({ application, role, developer }: ApplicationContext) {
  const update = useUpdateApplication(application.id);
  const credentials = useGitCredentials(application.project_id, role === 'owner');

  return (
    <div className="grid gap-10">
      {developer ? (
        <div className="grid gap-3">
          <p role="status" className="text-sm text-muted-foreground">
            {update.isSuccess
              ? 'Saved. Changes apply with the next deployment.'
              : 'Changes apply with the next deployment.'}
          </p>
          <ApplicationForm
            application={application}
            credentials={credentials.data?.items}
            error={update.error}
            pending={update.isPending}
            submitLabel="Save changes"
            onSubmit={(settings) => update.mutate(settings)}
          />
        </div>
      ) : (
        <dl className="grid gap-4 text-sm sm:grid-cols-2">
          {(
            [
              ['Branch', application.git_branch],
              ['Build context', application.context_dir],
              ['Dockerfile', application.dockerfile_path],
              ['Container port', application.container_port],
              ['Health check path', application.health_path ?? 'None'],
              ['Memory limit', `${application.memory_mb} MB`],
              ['CPU limit', `${application.cpu_millis} millicores`],
            ] as const
          ).map(([term, value]) => (
            <div key={term}>
              <dt className="text-muted-foreground">{term}</dt>
              <dd className="font-mono break-all">{value}</dd>
            </div>
          ))}
        </dl>
      )}
      {role === 'owner' ? <DeleteApplication application={application} /> : null}
    </div>
  );
}

function DeleteApplication({ application }: Pick<ApplicationContext, 'application'>) {
  const remove = useDeleteApplication(application.id);
  const router = useRouter();
  const [volumes, setVolumes] = useState(false);
  return (
    <section aria-labelledby="delete-heading" className="grid max-w-md gap-3">
      <h2 id="delete-heading" className="text-lg font-semibold">
        Delete application
      </h2>
      <p className="text-sm text-muted-foreground">
        Removes routes, containers and images. An offline server does this when it reconnects.
      </p>
      <FormError error={remove.error} />
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" checked={volumes} onChange={(event) => setVolumes(event.target.checked)} />
        Also delete volume data
      </label>
      <div>
        <ConfirmButton
          confirmLabel={volumes ? 'Delete application and data' : 'Delete application'}
          disabled={remove.isPending}
          onConfirm={() =>
            remove.mutate(volumes, {
              onSuccess: () => router.replace(`/projects/${application.project_id}`),
            })
          }
        >
          Delete…
        </ConfirmButton>
      </div>
    </section>
  );
}
