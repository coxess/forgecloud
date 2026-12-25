'use client';

import { useState, type FormEvent, type ReactNode } from 'react';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { SelectField } from '@/components/select-field';
import { Button } from '@/components/ui/button';
import type { Application, GitCredential, ProjectServer } from '@/lib/api/types';
import { useHydrated } from '@/lib/hooks';
import { readSettings, type ApplicationSettings } from './settings';

/** Settings shared by the create and edit forms. With `servers`, it creates. */
export function ApplicationForm({
  application,
  servers,
  credentials,
  error,
  pending,
  submitLabel,
  onSubmit,
  children,
}: {
  application?: Application;
  servers?: ProjectServer[];
  /** Undefined when the user may not list them. The current choice is then kept. */
  credentials: GitCredential[] | undefined;
  error: unknown;
  pending: boolean;
  submitLabel: string;
  onSubmit: (settings: ApplicationSettings, form: FormData) => void;
  children?: ReactNode;
}) {
  const hydrated = useHydrated();
  const [credential, setCredential] = useState(application?.git_credential_id ?? '');

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    onSubmit(readSettings(form), form);
  }

  const field = (
    name: keyof ApplicationSettings,
    label: string,
    props: Omit<Partial<Parameters<typeof FormField>[0]>, 'name' | 'label'> = {},
  ) => (
    <FormField
      label={label}
      name={name}
      autoComplete="off"
      autoCapitalize="none"
      spellCheck={false}
      defaultValue={application?.[name] ?? undefined}
      error={fieldErrorFor(error, name)}
      {...props}
    />
  );

  return (
    <form method="post" onSubmit={submit} className="grid max-w-md gap-4">
      <FormError error={error} />
      {field('name', 'Name', { required: true, maxLength: 100, autoCapitalize: 'words' })}
      {servers ? (
        <>
          <FormField
            label="Slug"
            name="slug"
            required
            maxLength={40}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            hint="Cannot be changed later."
            error={fieldErrorFor(error, 'slug')}
          />
          <SelectField
            label="Server"
            name="server_id"
            required
            hint="Cannot be changed later."
            error={fieldErrorFor(error, 'server_id')}
          >
            {servers.map((server) => (
              <option key={server.id} value={server.id}>
                {server.name} ({server.status})
              </option>
            ))}
          </SelectField>
        </>
      ) : null}
      {field('git_url', 'Repository URL', {
        required: true,
        type: 'url',
        maxLength: 2048,
        placeholder: 'https://github.com/acme/web.git',
      })}
      {field('git_branch', 'Branch', { required: true, maxLength: 255, defaultValue: application?.git_branch ?? 'main' })}
      {credentials ? (
        <SelectField
          label="Git credential"
          name="git_credential_id"
          value={credential}
          onChange={(event) => setCredential(event.target.value)}
          error={fieldErrorFor(error, 'git_credential_id')}
        >
          <option value="">None (public repository)</option>
          {credentials.map((item) => (
            <option key={item.id} value={item.id}>
              {item.name} ({item.host})
            </option>
          ))}
        </SelectField>
      ) : null}
      {field('context_dir', 'Build context', { maxLength: 1024, placeholder: '.' })}
      {field('dockerfile_path', 'Dockerfile path', { maxLength: 1024, placeholder: 'Dockerfile' })}
      {field('container_port', 'Container port', { required: true, type: 'number', min: 1, max: 65535 })}
      {field('health_path', 'Health check path', {
        maxLength: 1024,
        placeholder: '/healthz',
        hint: 'Leave empty to skip the HTTP check.',
      })}
      {field('health_timeout_seconds', 'Health check timeout (seconds)', { type: 'number', min: 5, max: 600 })}
      {field('memory_mb', 'Memory limit (MB)', { type: 'number', min: 32 })}
      {field('cpu_millis', 'CPU limit (millicores)', { type: 'number', min: 50, hint: '1000 is one CPU.' })}
      <div className="flex gap-2">
        <Button type="submit" disabled={!hydrated || pending}>
          {pending ? 'Saving…' : submitLabel}
        </Button>
        {children}
      </div>
    </form>
  );
}
