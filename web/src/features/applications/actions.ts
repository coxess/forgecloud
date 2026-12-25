import type { Application, ApplicationAction } from '@/lib/api/types';

export type LifecycleAction = 'start' | 'stop' | 'restart';

export const isActionRunning = (action: ApplicationAction | null) =>
  action?.status === 'pending' || action?.status === 'dispatched' || action?.status === 'running';

/** The actions that make sense now. The server remains the authority. */
export function availableActions(application: Pick<Application, 'status' | 'active_deployment'>): LifecycleAction[] {
  if (!application.active_deployment) return [];
  return application.status === 'stopped' ? ['start'] : ['restart', 'stop'];
}

const NAMES: Record<ApplicationAction['type'], string> = {
  start: 'Start',
  stop: 'Stop',
  restart: 'Restart',
  remove_volume: 'Volume removal',
};

/** One sentence about the latest action, or nothing once it has succeeded. */
export function actionSummary(action: ApplicationAction | null): string | null {
  if (!action || action.status === 'succeeded') return null;
  const name = NAMES[action.type] ?? 'Action';
  if (isActionRunning(action)) return `${name} in progress…`;
  const outcome = action.status === 'cancelled' ? 'was cancelled' : 'failed';
  return action.error ? `${name} ${outcome}: ${action.error.message}` : `${name} ${outcome}.`;
}
