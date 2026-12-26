import { TriangleAlert } from 'lucide-react';
import { Card, CardContent, CardHeader, CardTitle } from '@/components/ui/card';
import { Progress } from '@/components/ui/progress';
import type { ServerMetrics } from '@/lib/api/types';
import { clampPercent, formatBytes, formatPercent, percentOf } from '@/lib/format';

const HIGH_PERCENT = 90;

function Meter({ label, percent, detail }: { label: string; percent: number; detail?: string }) {
  return (
    <Card className="gap-3">
      <CardHeader>
        <CardTitle>
          <h3>{label}</h3>
        </CardTitle>
      </CardHeader>
      <CardContent className="grid gap-2">
        <p className="font-dot text-5xl font-extrabold tabular-nums">{formatPercent(percent)}</p>
        <Progress value={percent} aria-label={`${label} usage`} />
        {detail ? <p className="text-sm text-muted-foreground">{detail}</p> : null}
        {percent >= HIGH_PERCENT ? (
          <p className="flex items-center gap-1.5 text-sm font-medium text-warning">
            <TriangleAlert aria-hidden className="size-4" />
            High usage
          </p>
        ) : null}
      </CardContent>
    </Card>
  );
}

export function MetricCards({ metrics }: { metrics: ServerMetrics }) {
  return (
    <div className="grid gap-4 sm:grid-cols-3">
      <Meter label="CPU" percent={clampPercent(metrics.cpu_percent)} />
      <Meter
        label="Memory"
        percent={percentOf(metrics.memory_used_bytes, metrics.memory_total_bytes)}
        detail={`${formatBytes(metrics.memory_used_bytes)} of ${formatBytes(metrics.memory_total_bytes)}`}
      />
      <Meter
        label="Disk"
        percent={percentOf(metrics.disk_used_bytes, metrics.disk_total_bytes)}
        detail={`${formatBytes(metrics.disk_used_bytes)} of ${formatBytes(metrics.disk_total_bytes)}`}
      />
    </div>
  );
}
