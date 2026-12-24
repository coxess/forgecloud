'use client';

import { useMutation, useQueryClient } from '@tanstack/react-query';
import type { Route } from 'next';
import { useRouter } from 'next/navigation';
import type { FormEvent } from 'react';
import { fieldErrorFor, FormError } from '@/components/form-error';
import { FormField } from '@/components/form-field';
import { Button } from '@/components/ui/button';
import { api, unwrap } from '@/lib/api/client';
import type { LoginRequest } from '@/lib/api/types';
import { useHydrated } from '@/lib/hooks';
import { sessionKey } from './session';

/** `next` must already be a validated in-app path. */
export function LoginForm({ next }: { next: string }) {
  const router = useRouter();
  const queryClient = useQueryClient();
  const hydrated = useHydrated();
  const login = useMutation({
    mutationFn: (body: LoginRequest) => unwrap(api.POST('/auth/login', { body })),
    // Do not keep the password in the mutation cache.
    gcTime: 0,
    onSuccess: (session) => {
      queryClient.setQueryData(sessionKey, session);
      router.replace(next as Route);
    },
  });

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    login.mutate({
      email: String(form.get('email')).trim(),
      password: String(form.get('password')),
    });
  }

  const busy = login.isPending || login.isSuccess;
  return (
    <form method="post" onSubmit={submit} className="grid gap-4">
      <FormError error={login.error} />
      <FormField
        label="Email"
        name="email"
        type="email"
        autoComplete="username"
        maxLength={254}
        required
        error={fieldErrorFor(login.error, 'email')}
      />
      <FormField
        label="Password"
        name="password"
        type="password"
        autoComplete="current-password"
        maxLength={128}
        required
        error={fieldErrorFor(login.error, 'password')}
      />
      <Button type="submit" disabled={!hydrated || busy}>
        {busy ? 'Signing in…' : 'Sign in'}
      </Button>
    </form>
  );
}
