import type { StatusMap } from '@/components/tone-badge';
import type { Deployment } from '@/lib/api/types';

export const DEPLOYMENT_STATUS: StatusMap = {
  queued: ['Queued', 'wait'],
  preparing: ['Preparing', 'busy'],
  building: ['Building', 'busy'],
  starting: ['Starting', 'busy'],
  verifying: ['Verifying', 'busy'],
  routing: ['Routing', 'busy'],
  succeeded: ['Succeeded', 'good'],
  failed: ['Failed', 'bad'],
  cancelled: ['Cancelled', 'off'],
};

export const isFinished = (status: Deployment['status']) =>
  status === 'succeeded' || status === 'failed' || status === 'cancelled';

/** Once routing, the switch can no longer be cancelled. */
export const isCancellable = (status: Deployment['status']) => !isFinished(status) && status !== 'routing';
