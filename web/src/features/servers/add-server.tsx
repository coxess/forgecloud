'use client';

import { ShieldAlert } from 'lucide-react';
import Link from 'next/link';
import { useState, type FormEvent } from 'react';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { PageHeader } from '@/components/page-header';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { useIsAdmin } from '@/features/auth/session';
import { ApiError } from '@/lib/api/errors';
import type { CreateServerRequest, CreateServerResponse } from '@/lib/api/types';
import { useHydrated } from '@/lib/hooks';
import { EnrollmentPanel } from './enrollment-panel';
import { useCreateEnrollmentToken, useCreateServer, useServer } from './queries';
import { StatusBadge } from './status-badge';

export function AddServerView() {
  const isAdmin = useIsAdmin();
  const create = useCreateServer();

  if (!isAdmin) {
    return (
      <>
        <PageHeader title="Add server" />
        <Alert>
          <ShieldAlert aria-hidden />
          <AlertTitle>Administrators only</AlertTitle>
          <AlertDescription>Ask an administrator to add servers.</AlertDescription>
        </Alert>
      </>
    );
  }

  if (create.data) {
    return <RegisteredServer key={create.data.server.id} result={create.data} onAddAnother={create.reset} />;
  }

  return (
    <>
      <PageHeader
        title="Add server"
        description="Register a Linux host, then run the install command on it."
      />
      <AddServerForm onSubmit={create.mutate} pending={create.isPending} error={create.error} />
    </>
  );
}

function AddServerForm({
  onSubmit,
  pending,
  error,
}: {
  onSubmit: (body: CreateServerRequest) => void;
  pending: boolean;
  error: unknown;
}) {
  const hydrated = useHydrated();
  const [missingAddress, setMissingAddress] = useState(false);

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    const value = (name: string) => String(form.get(name)).trim();
    const ipv4 = value('public_ipv4');
    const ipv6 = value('public_ipv6');
    setMissingAddress(!ipv4 && !ipv6);
    if (!ipv4 && !ipv6) {
      element.querySelector<HTMLInputElement>('input[name="public_ipv4"]')?.focus();
      return;
    }
    onSubmit({
      name: value('name'),
      ...(ipv4 ? { public_ipv4: ipv4 } : {}),
      ...(ipv6 ? { public_ipv6: ipv6 } : {}),
    });
  }

  const nameTaken =
    error instanceof ApiError && error.code === 'already_exists'
      ? 'A server with this name already exists.'
      : undefined;
  const addressError = missingAddress ? 'Enter at least one public address.' : undefined;

  return (
    <form method="post" onSubmit={submit} className="grid max-w-md gap-4">
      {nameTaken ? null : <FormError error={error} />}
      <FormField
        label="Name"
        name="name"
        autoComplete="off"
        maxLength={63}
        required
        hint="For example fra-1."
        error={nameTaken ?? fieldErrorFor(error, 'name')}
      />
      <FormField
        label="Public IPv4 address"
        name="public_ipv4"
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        inputMode="decimal"
        placeholder="203.0.113.10"
        error={addressError ?? fieldErrorFor(error, 'public_ipv4')}
      />
      <FormField
        label="Public IPv6 address"
        name="public_ipv6"
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        placeholder="2001:db8::10"
        hint="Provide IPv4, IPv6 or both. Application domains must resolve here."
        error={addressError ?? fieldErrorFor(error, 'public_ipv6')}
      />
      <div className="flex gap-2">
        <Button type="submit" disabled={!hydrated || pending}>
          {pending ? 'Adding…' : 'Add server'}
        </Button>
        <Button asChild variant="ghost">
          <Link href="/servers">Cancel</Link>
        </Button>
      </div>
    </form>
  );
}

function RegisteredServer({
  result,
  onAddAnother,
}: {
  result: CreateServerResponse;
  onAddAnother: () => void;
}) {
  const serverId = result.server.id;
  const server = useServer(serverId);
  const renew = useCreateEnrollmentToken(serverId);
  const status = server.data?.status ?? result.server.status;

  return (
    <>
      <PageHeader title={`${result.server.name} added`}>
        <StatusBadge status={status} />
      </PageHeader>
      <div className="grid max-w-3xl gap-4">
        <EnrollmentPanel
          enrollment={renew.data ?? result.enrollment}
          status={status}
          onRegenerate={() => renew.mutate()}
          regenerating={renew.isPending}
          regenerateError={renew.error}
        />
        <div className="flex flex-wrap gap-2">
          <Button asChild>
            <Link href={`/servers/${serverId}`}>View server</Link>
          </Button>
          <Button type="button" variant="outline" onClick={onAddAnother}>
            Add another server
          </Button>
        </div>
      </div>
    </>
  );
}
