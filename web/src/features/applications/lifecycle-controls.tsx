'use client';

import { CircleAlert, Play, RotateCw, Square } from 'lucide-react';
import { ConfirmButton } from '@/components/confirm-button';
import { FormError } from '@/components/form-error';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import type { Application } from '@/lib/api/types';
import { formatDateTime } from '@/lib/format';
import { actionSummary, availableActions, isActionRunning } from './actions';
import { useLifecycleAction } from './queries';

/** Start, stop and restart, the latest action and when the health was last reported. */
export function LifecycleControls({ application, developer }: { application: Application; developer: boolean }) {
  const action = useLifecycleAction(application.id);
  const offered = developer ? availableActions(application) : [];
  const busy = action.isPending || isActionRunning(application.last_action);
  const summary = actionSummary(application.last_action);
  const failed = application.last_action?.status === 'failed';

  return (
    <div className="mb-4 grid justify-items-start gap-2">
      {offered.length > 0 ? (
        <div className="flex flex-wrap items-center gap-2">
          {offered.includes('start') ? (
            <Button type="button" size="sm" disabled={busy} onClick={() => action.mutate('start')}>
              <Play aria-hidden />
              Start
            </Button>
          ) : null}
          {offered.includes('restart') ? (
            <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => action.mutate('restart')}>
              <RotateCw aria-hidden />
              Restart
            </Button>
          ) : null}
          {offered.includes('stop') ? (
            <ConfirmButton confirmLabel="Stop application" disabled={busy} onConfirm={() => action.mutate('stop')}>
              <Square aria-hidden />
              Stop
            </ConfirmButton>
          ) : null}
        </div>
      ) : null}
      <FormError error={action.error} />
      {failed ? (
        <Alert variant="destructive">
          <CircleAlert aria-hidden />
          <AlertDescription className="break-words">{summary}</AlertDescription>
        </Alert>
      ) : summary ? (
        <p role="status" className="text-sm text-muted-foreground">
          {summary}
        </p>
      ) : null}
      {application.observed_at ? (
        <p className="text-sm text-muted-foreground">Health last reported {formatDateTime(application.observed_at)}.</p>
      ) : null}
    </div>
  );
}
