'use client';

import { useMutation, useQueryClient } from '@tanstack/react-query';
import { useRouter } from 'next/navigation';
import { useState, type FormEvent } from 'react';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { Button } from '@/components/ui/button';
import { api, unwrap } from '@/lib/api/client';
import type { BootstrapRequest } from '@/lib/api/types';
import { useHydrated } from '@/lib/hooks';
import { sessionKey } from './session';

/** Creates the first administrator with a one-time bootstrap token (F-01). */
export function SetupForm() {
  const router = useRouter();
  const queryClient = useQueryClient();
  const hydrated = useHydrated();
  const [mismatch, setMismatch] = useState(false);
  const bootstrap = useMutation({
    mutationFn: (body: BootstrapRequest) => unwrap(api.POST('/auth/bootstrap', { body })),
    // Do not keep the token and password in the mutation cache.
    gcTime: 0,
    onSuccess: (session) => {
      queryClient.setQueryData(sessionKey, session);
      router.replace('/');
    },
  });

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const element = event.currentTarget;
    const form = new FormData(element);
    const password = String(form.get('password'));
    const differs = password !== String(form.get('confirm_password'));
    setMismatch(differs);
    if (differs) {
      element.querySelector<HTMLInputElement>('input[name="confirm_password"]')?.focus();
      return;
    }
    bootstrap.mutate({
      token: String(form.get('token')).trim(),
      email: String(form.get('email')).trim(),
      display_name: String(form.get('display_name')).trim(),
      password,
    });
  }

  const busy = bootstrap.isPending || bootstrap.isSuccess;
  return (
    <form method="post" onSubmit={submit} className="grid gap-4">
      <FormError error={bootstrap.error} />
      <FormField
        label="Bootstrap token"
        name="token"
        autoComplete="off"
        autoCapitalize="none"
        spellCheck={false}
        maxLength={128}
        required
        className="font-mono"
        hint={
          <>
            Create one on the Control Plane host with{' '}
            <code className="font-mono break-all">
              docker compose exec server forgecloud-server admin create-bootstrap-token
            </code>
            . It is valid for 30 minutes.
          </>
        }
        error={fieldErrorFor(bootstrap.error, 'token')}
      />
      <FormField
        label="Your name"
        name="display_name"
        autoComplete="name"
        maxLength={100}
        required
        error={fieldErrorFor(bootstrap.error, 'display_name')}
      />
      <FormField
        label="Email"
        name="email"
        type="email"
        autoComplete="username"
        maxLength={254}
        required
        error={fieldErrorFor(bootstrap.error, 'email')}
      />
      <FormField
        label="Password"
        name="password"
        type="password"
        autoComplete="new-password"
        minLength={12}
        maxLength={128}
        required
        hint="12 to 128 characters. A long passphrase works well."
        error={fieldErrorFor(bootstrap.error, 'password')}
      />
      <FormField
        label="Confirm password"
        name="confirm_password"
        type="password"
        autoComplete="new-password"
        maxLength={128}
        required
        error={mismatch ? 'The passwords do not match.' : undefined}
      />
      <Button type="submit" disabled={!hydrated || busy}>
        {busy ? 'Creating administrator…' : 'Create administrator'}
      </Button>
    </form>
  );
}
