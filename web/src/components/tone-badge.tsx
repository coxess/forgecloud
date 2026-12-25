import { Ban, CircleCheck, CircleHelp, CircleX, Clock, LoaderCircle, TriangleAlert } from 'lucide-react';
import { cn } from 'cn';
import { Badge } from '@/components/ui/badge';

const TONES = {
  good: { icon: CircleCheck, className: 'text-success' },
  bad: { icon: CircleX, className: 'text-destructive' },
  warn: { icon: TriangleAlert, className: 'text-warning' },
  wait: { icon: Clock, className: 'text-warning' },
  busy: { icon: LoaderCircle, className: 'text-foreground' },
  off: { icon: Ban, className: 'text-muted-foreground' },
  unknown: { icon: CircleHelp, className: 'text-muted-foreground' },
} as const;

export type Tone = keyof typeof TONES;
export type StatusMap = Record<string, [label: string, tone: Tone]>;

/** Clients must tolerate enum values added later (docs/04-api/api-overview.md). */
export function statusOf(map: StatusMap, status: string): [string, Tone] {
  return (Object.hasOwn(map, status) ? map[status] : undefined) ?? ['Unknown', 'unknown'];
}

/** Every status has its own word and an icon, so colour is never the only signal. */
export function ToneBadge({ map, status }: { map: StatusMap; status: string }) {
  const [label, tone] = statusOf(map, status);
  const { icon: Icon, className } = TONES[tone];
  return (
    <Badge variant="outline" className={cn('gap-1.5', className)}>
      <Icon aria-hidden />
      {label}
    </Badge>
  );
}
