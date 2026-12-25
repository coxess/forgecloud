import type { StatusMap } from '@/components/tone-badge';

export const APPLICATION_STATUS: StatusMap = {
  not_deployed: ['Not deployed', 'off'],
  running: ['Running', 'good'],
  unhealthy: ['Unhealthy', 'warn'],
  crashed: ['Crashed', 'bad'],
  stopped: ['Stopped', 'off'],
  unknown: ['Unknown', 'unknown'],
};

export const DOMAIN_STATUS: StatusMap = {
  pending_dns: ['Waiting for DNS', 'wait'],
  provisioning: ['Provisioning', 'busy'],
  active: ['Active', 'good'],
  error: ['Error', 'bad'],
};
