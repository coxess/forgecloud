'use client';

import { Globe } from 'lucide-react';
import type { FormEvent } from 'react';
import { ConfirmButton } from '@/components/confirm-button';
import { CopyButton } from '@/components/copy-button';
import { EmptyState } from '@/components/empty-state';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { QueryState } from '@/components/query-state';
import { ToneBadge } from '@/components/tone-badge';
import { Button } from '@/components/ui/button';
import type { Domain } from '@/lib/api/types';
import { formText } from '@/lib/form';
import { useHydrated } from '@/lib/hooks';
import { ApplicationShell } from './application-shell';
import { useDomainActions, useDomains } from './queries';
import { DOMAIN_STATUS } from './status';

export function DomainsView({ applicationId }: { applicationId: string }) {
  return (
    <ApplicationShell applicationId={applicationId}>
      {({ developer }) => <Domains applicationId={applicationId} developer={developer} />}
    </ApplicationShell>
  );
}

function Domains({ applicationId, developer }: { applicationId: string; developer: boolean }) {
  const domains = useDomains(applicationId);
  const { add, check, remove } = useDomainActions(applicationId);
  const hydrated = useHydrated();

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const element = event.currentTarget;
    add.mutate(formText(new FormData(element), 'hostname'), { onSuccess: () => element.reset() });
  }

  return (
    <div className="grid gap-6">
      <FormError error={check.error ?? remove.error} />
      <QueryState
        query={domains}
        isEmpty={(data) => data.items.length === 0}
        empty={
          <EmptyState icon={Globe} title="No domains yet">
            Add a domain to reach this application over HTTPS.
          </EmptyState>
        }
      >
        {(data) => (
          <ul className="grid gap-3">
            {data.items.map((domain) => (
              <li key={domain.id} className="grid gap-2 rounded-lg border p-4">
                <div className="flex flex-wrap items-center gap-3">
                  <h2 className="font-semibold break-all">{domain.hostname}</h2>
                  <ToneBadge map={DOMAIN_STATUS} status={domain.status} />
                  {developer ? (
                    <span className="ml-auto inline-flex gap-1">
                      <Button
                        type="button"
                        variant="outline"
                        size="sm"
                        aria-label={`Check ${domain.hostname} now`}
                        disabled={check.isPending}
                        onClick={() => check.mutate(domain.id)}
                      >
                        {check.isPending && check.variables === domain.id ? 'Checking…' : 'Check now'}
                      </Button>
                      <ConfirmButton
                        label={`Remove ${domain.hostname}`}
                        confirmLabel="Remove"
                        disabled={remove.isPending}
                        onConfirm={() => remove.mutate(domain.id)}
                      >
                        Remove
                      </ConfirmButton>
                    </span>
                  ) : null}
                </div>
                {domain.last_error ? <p className="text-sm text-destructive">{domain.last_error}</p> : null}
                {domain.status !== 'active' ? <DnsRecords domain={domain} /> : null}
              </li>
            ))}
          </ul>
        )}
      </QueryState>
      {developer ? (
        <form method="post" onSubmit={submit} className="grid max-w-md gap-3">
          <FormError error={add.error} />
          <FormField
            label="Domain"
            name="hostname"
            required
            maxLength={253}
            autoComplete="off"
            autoCapitalize="none"
            spellCheck={false}
            placeholder="app.example.com"
            error={fieldErrorFor(add.error, 'hostname')}
          />
          <Button type="submit" className="justify-self-start" disabled={!hydrated || add.isPending}>
            {add.isPending ? 'Adding…' : 'Add domain'}
          </Button>
        </form>
      ) : null}
    </div>
  );
}

function DnsRecords({ domain }: { domain: Domain }) {
  return (
    <div className="grid gap-1 text-sm">
      <p className="text-muted-foreground">Create these DNS records:</p>
      <ul className="grid gap-1">
        {domain.expected_records.map((record) => (
          <li key={`${record.type}:${record.value}`} className="flex flex-wrap items-center gap-2">
            <code className="break-all">
              {domain.hostname} {record.type} {record.value}
            </code>
            <CopyButton value={record.value} what={`${record.type} value`} />
          </li>
        ))}
      </ul>
    </div>
  );
}
