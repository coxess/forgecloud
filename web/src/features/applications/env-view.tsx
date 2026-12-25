'use client';

import { TriangleAlert } from 'lucide-react';
import { useId, useState, type FormEvent } from 'react';
import { ConfirmButton } from '@/components/confirm-button';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { QueryState } from '@/components/query-state';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Label } from '@/components/ui/label';
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow } from '@/components/ui/table';
import type { EnvVar } from '@/lib/api/types';
import { useHydrated } from '@/lib/hooks';
import { ApplicationShell } from './application-shell';
import { useEnvVars, useUpdateEnvVars } from './queries';

export function EnvView({ applicationId }: { applicationId: string }) {
  return (
    <ApplicationShell applicationId={applicationId}>
      {({ developer, role }) =>
        developer ? (
          <Variables applicationId={applicationId} />
        ) : role ? (
          <p className="text-sm text-muted-foreground">Variables are visible to developers and owners.</p>
        ) : null
      }
    </ApplicationShell>
  );
}

function Variables({ applicationId }: { applicationId: string }) {
  const env = useEnvVars(applicationId, true);
  const update = useUpdateEnvVars(applicationId);
  // Remounts the form, to prefill it or to clear it after saving.
  const [draft, setDraft] = useState<{ variable?: EnvVar; version: number }>({ version: 0 });

  return (
    <div className="grid gap-6">
      {env.data?.pending_changes ? (
        <Alert role="status">
          <TriangleAlert aria-hidden />
          <AlertTitle>Changes not deployed yet</AlertTitle>
          <AlertDescription>Deploy or redeploy to apply them.</AlertDescription>
        </Alert>
      ) : null}
      <FormError error={update.error} />
      <QueryState
        query={env}
        isEmpty={(data) => data.items.length === 0}
        empty={<p className="text-sm text-muted-foreground">No variables yet.</p>}
      >
        {(data) => (
          <Table>
            <TableCaption className="sr-only">Environment variables</TableCaption>
            <TableHeader>
              <TableRow>
                <TableHead>Key</TableHead>
                <TableHead>Value</TableHead>
                <TableHead className="hidden sm:table-cell">At build</TableHead>
                <TableHead>
                  <span className="sr-only">Actions</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {data.items.map((variable) => (
                <TableRow key={variable.key}>
                  <TableCell className="font-mono text-xs">{variable.key}</TableCell>
                  <TableCell className="max-w-64 truncate font-mono text-xs">
                    {variable.is_secret ? <span className="text-muted-foreground">Secret, hidden</span> : variable.value}
                  </TableCell>
                  <TableCell className="hidden sm:table-cell">{variable.available_at_build ? 'Yes' : 'No'}</TableCell>
                  <TableCell className="text-right">
                    <span className="inline-flex gap-1">
                      <Button
                        type="button"
                        variant="ghost"
                        size="sm"
                        aria-label={`Edit ${variable.key}`}
                        onClick={() => setDraft((current) => ({ variable, version: current.version + 1 }))}
                      >
                        Edit
                      </Button>
                      <ConfirmButton
                        label={`Remove ${variable.key}`}
                        confirmLabel="Remove"
                        disabled={update.isPending}
                        onConfirm={() => update.mutate({ unset: [variable.key] })}
                      >
                        Remove
                      </ConfirmButton>
                    </span>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </QueryState>
      <VariableForm
        key={draft.version}
        variable={draft.variable}
        update={update}
        onSaved={() => setDraft((current) => ({ version: current.version + 1 }))}
      />
    </div>
  );
}

function VariableForm({
  variable,
  update,
  onSaved,
}: {
  variable: EnvVar | undefined;
  update: ReturnType<typeof useUpdateEnvVars>;
  onSaved: () => void;
}) {
  const hydrated = useHydrated();
  const valueId = useId();

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    update.mutate(
      {
        set: [
          {
            key: String(form.get('key')).trim(),
            // Not trimmed: whitespace can be part of a value.
            value: String(form.get('value')).replaceAll('\r\n', '\n'),
            is_secret: form.has('is_secret'),
            available_at_build: form.has('available_at_build'),
          },
        ],
      },
      { onSuccess: onSaved },
    );
  }

  return (
    <form method="post" onSubmit={submit} className="grid max-w-md gap-4">
      <h2 className="text-lg font-semibold">{variable ? `Change ${variable.key}` : 'Add a variable'}</h2>
      <FormField
        label="Key"
        name="key"
        required
        maxLength={128}
        pattern="[A-Za-z_][A-Za-z0-9_]*"
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        defaultValue={variable?.key}
        readOnly={variable !== undefined}
        autoFocus={variable !== undefined}
        hint="Letters, digits and underscores. PORT is reserved."
        error={fieldErrorFor(update.error, 'key')}
      />
      <div className="grid gap-2">
        <Label htmlFor={valueId}>Value</Label>
        <textarea
          id={valueId}
          name="value"
          rows={3}
          maxLength={32768}
          autoComplete="off"
          spellCheck={false}
          defaultValue={variable?.value ?? ''}
          className="w-full rounded-md border bg-background px-3 py-2 font-mono text-sm outline-none focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/50"
        />
        {variable?.is_secret ? (
          <p className="text-sm text-muted-foreground">Saving replaces the stored secret with this value.</p>
        ) : null}
      </div>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" name="is_secret" defaultChecked={variable?.is_secret ?? true} />
        Secret (never shown again)
      </label>
      <label className="flex items-center gap-2 text-sm">
        <input type="checkbox" name="available_at_build" defaultChecked={variable?.available_at_build ?? false} />
        Available at build time
      </label>
      <div className="flex gap-2">
        <Button type="submit" disabled={!hydrated || update.isPending}>
          {update.isPending ? 'Saving…' : 'Save variable'}
        </Button>
        {variable ? (
          <Button type="button" variant="ghost" onClick={onSaved}>
            Cancel
          </Button>
        ) : null}
      </div>
    </form>
  );
}
