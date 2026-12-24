'use client';

import { CircleCheck, KeyRound, LoaderCircle, RefreshCw } from 'lucide-react';
import { CopyButton } from '@/components/copy-button';
import { FormError } from '@/components/form-error';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from '@/components/ui/card';
import type { Enrollment, ServerStatus } from '@/lib/api/types';
import { formatCountdown, formatDateTime } from '@/lib/format';
import { useNow } from '@/lib/hooks';

interface EnrollmentPanelProps {
  enrollment: Enrollment;
  status: ServerStatus | undefined;
  onRegenerate: () => void;
  regenerating: boolean;
  regenerateError: unknown;
}

/**
 * Shows the install command and one-time token. The token exists only in memory:
 * it is never written to storage, the URL or the query cache.
 */
export function EnrollmentPanel({
  enrollment,
  status,
  onRegenerate,
  regenerating,
  regenerateError,
}: EnrollmentPanelProps) {
  const now = useNow(1_000);
  const remaining = new Date(enrollment.expires_at).getTime() - now;
  const expired = remaining <= 0;
  const connected = status === 'online';

  return (
    <Card>
      <CardHeader>
        <CardTitle>
          <h2>Install the agent</h2>
        </CardTitle>
        <CardDescription>
          Run the command on the server with root access, then paste the token when the installer
          asks for it.
        </CardDescription>
      </CardHeader>
      <CardContent className="grid gap-5">
        <Alert role="note">
          <KeyRound aria-hidden />
          <AlertTitle>The token is shown only once</AlertTitle>
          <AlertDescription>
            Copy it now. After you leave this page you can only create a new one.
          </AlertDescription>
        </Alert>

        <Secret label="1. Install command" what="command" value={enrollment.command} />
        <Secret label="2. One-time token" what="token" value={enrollment.token} />

        <p className="text-sm">
          {expired ? (
            <strong className="text-destructive">This token has expired.</strong>
          ) : (
            <>
              Token expires {formatDateTime(enrollment.expires_at)},{' '}
              <span className="tabular-nums">{formatCountdown(remaining)}</span> from now.
            </>
          )}
        </p>

        <p role="status" className="flex items-center gap-2 text-sm font-medium">
          {connected ? (
            <>
              <CircleCheck aria-hidden className="size-4 text-success" />
              The agent is connected.
            </>
          ) : (
            <>
              <LoaderCircle aria-hidden className="size-4 animate-spin motion-reduce:animate-none" />
              Waiting for the agent to connect…
            </>
          )}
        </p>

        <FormError error={regenerateError} />
        {connected ? null : (
          <Button
            type="button"
            variant={expired ? 'default' : 'outline'}
            className="justify-self-start"
            onClick={onRegenerate}
            disabled={regenerating}
          >
            <RefreshCw aria-hidden />
            Replace with a new token
          </Button>
        )}
      </CardContent>
    </Card>
  );
}

function Secret({ label, what, value }: { label: string; what: string; value: string }) {
  return (
    <div className="grid gap-2">
      <h3 className="text-sm font-medium">{label}</h3>
      <pre
        tabIndex={0}
        aria-label={label}
        className="overflow-x-auto rounded-md border bg-muted p-3 font-mono text-sm whitespace-pre-wrap break-all select-all"
      >
        {value}
      </pre>
      <CopyButton value={value} what={what} />
    </div>
  );
}
