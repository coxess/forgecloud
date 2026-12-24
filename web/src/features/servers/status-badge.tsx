import { Ban, CircleCheck, CircleHelp, CircleX, Clock, type LucideIcon } from 'lucide-react';
import { Badge } from '@/components/ui/badge';
import type { ServerStatus } from '@/lib/api/types';
import { cn } from 'cn';

interface StatusStyle {
  label: string;
  icon: LucideIcon;
  className: string;
}

/** Every status has its own icon and word, so colour is never the only signal. */
export const SERVER_STATUS: Record<ServerStatus, StatusStyle> = {
  online: { label: 'Online', icon: CircleCheck, className: 'text-success' },
  offline: { label: 'Offline', icon: CircleX, className: 'text-destructive' },
  pending: { label: 'Pending', icon: Clock, className: 'text-warning' },
  revoked: { label: 'Revoked', icon: Ban, className: 'text-muted-foreground' },
};

// Clients must tolerate enum values added later (docs/04-api/api-overview.md).
const UNKNOWN: StatusStyle = { label: 'Unknown', icon: CircleHelp, className: 'text-muted-foreground' };

export function statusStyle(status: string): StatusStyle {
  return Object.hasOwn(SERVER_STATUS, status) ? SERVER_STATUS[status as ServerStatus] : UNKNOWN;
}

export function StatusBadge({ status }: { status: ServerStatus }) {
  const { label, icon: Icon, className } = statusStyle(status);
  return (
    <Badge variant="outline" className={cn('gap-1.5', className)}>
      <Icon aria-hidden />
      {label}
    </Badge>
  );
}
