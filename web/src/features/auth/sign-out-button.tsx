'use client';

import { useMutation } from '@tanstack/react-query';
import { LogOut } from 'lucide-react';
import { Button } from '@/components/ui/button';
import { api, unwrap } from '@/lib/api/client';
import { isSessionExpired } from '@/lib/api/errors';

// A full navigation discards all cached data of the signed-out user.
const leave = () => window.location.replace('/login');

export function SignOutButton() {
  const signOut = useMutation({
    mutationFn: () => unwrap(api.POST('/auth/logout')),
    onSuccess: leave,
    onError: (error) => {
      if (isSessionExpired(error)) leave();
    },
  });

  return (
    <div className="flex items-center gap-2">
      {signOut.isError && !isSessionExpired(signOut.error) ? (
        <span role="alert" className="text-sm text-destructive">
          Sign out failed
        </span>
      ) : null}
      <Button
        type="button"
        variant="outline"
        size="sm"
        disabled={signOut.isPending || signOut.isSuccess}
        onClick={() => signOut.mutate()}
      >
        <LogOut aria-hidden />
        Sign out
      </Button>
    </div>
  );
}
