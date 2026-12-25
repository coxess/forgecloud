'use client';

import { HardDrive } from 'lucide-react';
import type { FormEvent } from 'react';
import { ConfirmButton } from '@/components/confirm-button';
import { EmptyState } from '@/components/empty-state';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { QueryState } from '@/components/query-state';
import { Button } from '@/components/ui/button';
import { formText } from '@/lib/form';
import { useHydrated } from '@/lib/hooks';
import { ApplicationShell, type ApplicationContext } from './application-shell';
import { useVolumeActions, useVolumes } from './queries';

export function VolumesView({ applicationId }: { applicationId: string }) {
  return (
    <ApplicationShell applicationId={applicationId}>{(context) => <Volumes {...context} />}</ApplicationShell>
  );
}

function Volumes({ application, developer }: ApplicationContext) {
  const volumes = useVolumes(application.id);
  const { add, remove } = useVolumeActions(application.id);
  const hydrated = useHydrated();
  const removable = application.status === 'stopped' || application.status === 'not_deployed';

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    add.mutate(
      { name: formText(form, 'name'), mount_path: formText(form, 'mount_path') },
      { onSuccess: () => element.reset() },
    );
  }

  return (
    <div className="grid gap-6">
      <p className="max-w-prose text-sm text-muted-foreground">
        Volumes keep data across deployments. An application with a volume stops the old version before it starts the
        new one, so each deployment has a short downtime.
      </p>
      <FormError error={remove.error} />
      <QueryState
        query={volumes}
        isEmpty={(data) => data.items.length === 0}
        empty={
          <EmptyState icon={HardDrive} title="No volumes">
            Data written inside the container is lost on the next deployment.
          </EmptyState>
        }
      >
        {(data) => (
          <ul className="divide-y rounded-lg border">
            {data.items.map((volume) => (
              <li key={volume.id} className="flex flex-wrap items-center gap-3 px-4 py-2 text-sm">
                <span className="font-medium">{volume.name}</span>
                <span className="font-mono text-xs break-all text-muted-foreground">{volume.mount_path}</span>
                {volume.deleting ? (
                  <span className="ml-auto text-muted-foreground">Deleting…</span>
                ) : developer ? (
                  <span className="ml-auto">
                    <ConfirmButton
                      label={`Delete ${volume.name}`}
                      confirmLabel="Delete volume and data"
                      disabled={!removable || remove.isPending}
                      onConfirm={() => remove.mutate(volume.id)}
                    >
                      Delete
                    </ConfirmButton>
                  </span>
                ) : null}
              </li>
            ))}
          </ul>
        )}
      </QueryState>
      {developer && !removable && (volumes.data?.items.length ?? 0) > 0 ? (
        <p className="text-sm text-muted-foreground">Stop the application to delete a volume.</p>
      ) : null}
      {developer ? (
        <form method="post" onSubmit={submit} className="grid max-w-md gap-3">
          <h2 className="text-lg font-semibold">Add a volume</h2>
          <p className="text-sm text-muted-foreground">It is mounted from the next deployment on.</p>
          <FormError error={add.error} />
          <FormField
            label="Volume name"
            name="name"
            required
            maxLength={40}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="data"
            error={fieldErrorFor(add.error, 'name')}
          />
          <FormField
            label="Mount path"
            name="mount_path"
            required
            minLength={2}
            maxLength={255}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="/data"
            error={fieldErrorFor(add.error, 'mount_path')}
          />
          <Button type="submit" className="justify-self-start" disabled={!hydrated || add.isPending}>
            {add.isPending ? 'Adding…' : 'Add volume'}
          </Button>
        </form>
      ) : null}
    </div>
  );
}
