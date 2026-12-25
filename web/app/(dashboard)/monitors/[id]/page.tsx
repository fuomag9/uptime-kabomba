"use client";

import { Fragment, useMemo, useState } from 'react';
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { apiClient, Heartbeat, PageChangeSnapshot } from '@/lib/api';
import { useParams, useRouter } from 'next/navigation';
import Link from 'next/link';
import { useMonitorHeartbeat } from '@/hooks/useMonitorHeartbeats';
import PeriodSelector, { PeriodType } from '@/components/ui/PeriodSelector';
import HeartbeatChart from '@/components/monitors/HeartbeatChart';
import { Card, CardContent } from '@/components/ui/card';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import {
  Table,
  TableHeader,
  TableBody,
  TableRow,
  TableHead,
  TableCell,
} from '@/components/ui/table';
import {
  AlertDialog,
  AlertDialogTrigger,
  AlertDialogContent,
  AlertDialogHeader,
  AlertDialogTitle,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogCancel,
  AlertDialogAction,
} from '@/components/ui/alert-dialog';
import {
  AlertTriangle,
  Check,
  ChevronDown,
  ChevronLeft,
  ChevronRight,
  Clock,
  Copy,
  ExternalLink,
  Gauge,
  Pause,
  Play,
  ShieldCheck,
  Timer,
} from 'lucide-react';
import { toast } from 'sonner';

function formatRelativeTime(date: Date): string {
  const now = new Date();
  const diffMs = now.getTime() - date.getTime();
  const diffSec = Math.max(0, Math.floor(diffMs / 1000));
  const diffMin = Math.floor(diffSec / 60);
  const diffHour = Math.floor(diffMin / 60);
  const diffDay = Math.floor(diffHour / 24);

  if (diffSec < 60) return `${diffSec}s ago`;
  if (diffMin < 60) return `${diffMin}m ago`;
  if (diffHour < 24) return `${diffHour}h ago`;
  return `${diffDay}d ago`;
}

function getUptimeColor(pct: number): string {
  if (pct >= 99.5) return 'text-green-600 dark:text-green-400';
  if (pct >= 95) return 'text-yellow-600 dark:text-yellow-400';
  return 'text-red-600 dark:text-red-400';
}

const STATUS_COLORS = {
  0: { bg: 'bg-red-100 dark:bg-red-900/20', text: 'text-red-800 dark:text-red-200', label: 'Down', dot: 'bg-red-500' },
  1: { bg: 'bg-green-100 dark:bg-green-900/20', text: 'text-green-800 dark:text-green-200', label: 'Up', dot: 'bg-green-500' },
  2: { bg: 'bg-yellow-100 dark:bg-yellow-900/20', text: 'text-yellow-800 dark:text-yellow-200', label: 'Pending', dot: 'bg-yellow-500' },
  3: { bg: 'bg-blue-100 dark:bg-blue-900/20', text: 'text-blue-800 dark:text-blue-200', label: 'Maintenance', dot: 'bg-blue-500' },
};

const STATUS_BADGE_VARIANT: Record<number, 'default' | 'destructive' | 'secondary'> = {
  0: 'destructive',
  1: 'default',
  2: 'secondary',
  3: 'secondary',
};

export default function MonitorDetailPage() {
  const params = useParams();
  const router = useRouter();
  const queryClient = useQueryClient();
  const monitorId = parseInt(params.id as string);

  const [showDeleteConfirm, setShowDeleteConfirm] = useState(false);
  const [selectedPeriod, setSelectedPeriod] = useState<PeriodType>('1h');
  const [customRange, setCustomRange] = useState<{ start: Date; end: Date } | null>(null);
  const [copiedTarget, setCopiedTarget] = useState(false);
  const [expandedRowKey, setExpandedRowKey] = useState<string | null>(null);
  const [previewSnapshot, setPreviewSnapshot] = useState<{
    snapshot: PageChangeSnapshot;
    type: 'screenshot' | 'diff' | 'baseline';
  } | null>(null);

  const realtimeHeartbeat = useMonitorHeartbeat(monitorId);

  const { data: monitor, isLoading: isLoadingMonitor } = useQuery({
    queryKey: ['monitor', monitorId],
    queryFn: () => apiClient.getMonitor(monitorId),
    refetchInterval: 10000,
  });

  const { data: heartbeats, isLoading: isLoadingHeartbeats } = useQuery({
    queryKey: ['heartbeats', monitorId, selectedPeriod, customRange?.start?.toISOString(), customRange?.end?.toISOString()],
    queryFn: () => {
      if (selectedPeriod === 'custom' && customRange) {
        return apiClient.getHeartbeats(monitorId, {
          startTime: customRange.start.toISOString(),
          endTime: customRange.end.toISOString(),
        });
      }
      return apiClient.getHeartbeats(monitorId, {
        period: selectedPeriod as '1h' | '3h' | '6h' | '24h',
      });
    },
    refetchInterval: selectedPeriod === '1h' ? 5000 : false,
  });

  const { data: uptime24h } = useQuery({
    queryKey: ['monitor-uptime', monitorId, '24h'],
    queryFn: () => apiClient.getMonitorUptime(monitorId, '24h'),
    refetchInterval: 60000,
  });

  const { data: uptime30d } = useQuery({
    queryKey: ['monitor-uptime', monitorId, '30d'],
    queryFn: () => apiClient.getMonitorUptime(monitorId, '30d'),
    refetchInterval: 300000,
  });

  const { data: snapshots = [] } = useQuery({
    queryKey: ['monitor-snapshots', monitorId],
    queryFn: () => apiClient.getMonitorSnapshots(monitorId, 10),
    enabled: monitor?.type === 'page_change',
    refetchInterval: 60000,
  });

  // Merge real-time WebSocket heartbeat into displayed list when newer than API data
  const mergedHeartbeats = useMemo<Heartbeat[]>(() => {
    const base = heartbeats ?? [];
    if (!realtimeHeartbeat) return base;
    if (selectedPeriod === 'custom') return base;

    const rtTime = new Date(realtimeHeartbeat.time).getTime();
    if (Number.isNaN(rtTime)) return base;

    const latestApiTime = base.length > 0 ? new Date(base[0].time).getTime() : 0;
    if (rtTime <= latestApiTime) return base;

    return [
      {
        id: -rtTime,
        monitor_id: monitorId,
        status: realtimeHeartbeat.status,
        ping: realtimeHeartbeat.ping,
        important: false,
        message: realtimeHeartbeat.message,
        time: realtimeHeartbeat.time,
      },
      ...base,
    ];
  }, [heartbeats, realtimeHeartbeat, selectedPeriod, monitorId]);

  const handlePeriodChange = (period: PeriodType, range?: { start: Date; end: Date }) => {
    setSelectedPeriod(period);
    if (period === 'custom' && range) {
      setCustomRange(range);
    }
  };

  const handleCopyTarget = async () => {
    if (!monitor?.url) return;
    try {
      await navigator.clipboard.writeText(monitor.url);
      setCopiedTarget(true);
      toast.success('Target copied to clipboard');
      setTimeout(() => setCopiedTarget(false), 2000);
    } catch {
      toast.error('Failed to copy to clipboard');
    }
  };

  const deleteMutation = useMutation({
    mutationFn: () => apiClient.deleteMonitor(monitorId),
    onSuccess: () => {
      toast.success('Monitor deleted');
      queryClient.invalidateQueries({ queryKey: ['monitors'] });
      router.push('/monitors');
    },
    onError: (err: any) => {
      toast.error(err?.message || 'Failed to delete monitor');
    },
  });

  const toggleActiveMutation = useMutation({
    mutationFn: () => apiClient.updateMonitor(monitorId, {
      name: monitor!.name,
      type: monitor!.type,
      url: monitor!.url,
      interval: monitor!.interval,
      timeout: monitor!.timeout,
      resend_interval: monitor!.resend_interval,
      ip_version: monitor!.ip_version,
      active: !monitor!.active,
      config: monitor!.config,
    }),
    onSuccess: (updated) => {
      toast.success(updated.active ? 'Monitor resumed' : 'Monitor paused');
      queryClient.invalidateQueries({ queryKey: ['monitor', monitorId] });
      queryClient.invalidateQueries({ queryKey: ['monitors'] });
    },
    onError: (err: any) => {
      toast.error(err?.message || 'Failed to update monitor status');
    },
  });

  // Period metrics (excluding pending/maintenance to match backend uptime math)
  const periodStats = useMemo(() => {
    const countable = mergedHeartbeats.filter((h) => h.status === 0 || h.status === 1);
    const upCount = countable.filter((h) => h.status === 1).length;
    const uptimePct = countable.length > 0 ? (upCount / countable.length) * 100 : null;

    const healthyPings = mergedHeartbeats
      .filter((h) => h.status === 1 && h.ping > 0)
      .map((h) => h.ping);
    const avgPing = healthyPings.length > 0
      ? healthyPings.reduce((sum, p) => sum + p, 0) / healthyPings.length
      : 0;
    const minPing = healthyPings.length > 0 ? Math.min(...healthyPings) : 0;
    const maxPing = healthyPings.length > 0 ? Math.max(...healthyPings) : 0;

    return { uptimePct, avgPing, minPing, maxPing, totalCountable: countable.length };
  }, [mergedHeartbeats]);

  const stripHeartbeats = useMemo(
    () => mergedHeartbeats.slice(0, 50).reverse(),
    [mergedHeartbeats]
  );

  if (isLoadingMonitor) {
    return (
      <div className="space-y-6">
        <div className="flex items-center gap-2">
          <Skeleton className="h-5 w-5" />
          <Skeleton className="h-8 w-48" />
          <Skeleton className="h-5 w-12" />
        </div>
        <Skeleton className="h-4 w-64" />
        <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
          <Skeleton className="h-24" />
          <Skeleton className="h-24" />
          <Skeleton className="h-24" />
          <Skeleton className="h-24" />
        </div>
        <Skeleton className="h-64" />
      </div>
    );
  }

  if (!monitor) {
    return (
      <div className="text-center py-12">
        <p className="text-sm text-muted-foreground">Monitor not found</p>
        <Link href="/monitors" className="mt-4 inline-block text-primary hover:underline">
          Back to monitors
        </Link>
      </div>
    );
  }

  const latestHeartbeat = mergedHeartbeats.length > 0 ? mergedHeartbeats[0] : null;
  const statusStyle = latestHeartbeat
    ? (STATUS_COLORS[latestHeartbeat.status as keyof typeof STATUS_COLORS] ?? STATUS_COLORS[2])
    : STATUS_COLORS[2];
  const badgeVariant = latestHeartbeat
    ? (STATUS_BADGE_VARIANT[latestHeartbeat.status as keyof typeof STATUS_BADGE_VARIANT] ?? 'secondary')
    : 'secondary';
  const isExternalURL = /^https?:\/\//i.test(monitor.url);

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="sm:flex sm:items-center sm:justify-between gap-4">
        <div className="min-w-0 flex-1">
          <div className="flex flex-wrap items-center gap-2">
            <Link
              href="/monitors"
              className="text-muted-foreground hover:text-foreground transition-colors"
              aria-label="Back to monitors"
            >
              <ChevronLeft className="h-5 w-5" />
            </Link>
            <h1 className="text-2xl font-semibold text-foreground truncate">
              {monitor.name}
            </h1>
            <Badge
              variant={badgeVariant}
              className={`${statusStyle.bg} ${statusStyle.text}`}
            >
              {statusStyle.label}
            </Badge>
            {!monitor.active && (
              <Badge variant="outline" className="gap-1">
                <Pause className="h-3 w-3" />
                Paused
              </Badge>
            )}
          </div>
          <div className="mt-1.5 ml-7 flex flex-wrap items-center gap-2 text-sm text-muted-foreground">
            <span className="rounded bg-muted px-1.5 py-0.5 text-[11px] font-medium uppercase">
              {monitor.type}
            </span>
            <span className="font-mono text-xs break-all">{monitor.url}</span>
            <Button
              variant="ghost"
              size="icon"
              className="h-6 w-6"
              onClick={handleCopyTarget}
              title="Copy target"
            >
              {copiedTarget ? (
                <Check className="h-3.5 w-3.5 text-green-600" />
              ) : (
                <Copy className="h-3.5 w-3.5" />
              )}
            </Button>
            {isExternalURL && (
              <a
                href={monitor.url}
                target="_blank"
                rel="noopener noreferrer"
                className="text-muted-foreground hover:text-foreground transition-colors"
                title="Open in new tab"
              >
                <ExternalLink className="h-3.5 w-3.5" />
              </a>
            )}
          </div>
        </div>
        <div className="mt-4 flex flex-wrap gap-2 sm:mt-0">
          <Button
            variant="outline"
            onClick={() => toggleActiveMutation.mutate()}
            disabled={toggleActiveMutation.isPending}
          >
            {monitor.active ? (
              <>
                <Pause className="mr-1.5 h-4 w-4" />
                Pause
              </>
            ) : (
              <>
                <Play className="mr-1.5 h-4 w-4" />
                Resume
              </>
            )}
          </Button>
          <Button variant="outline" asChild>
            <Link href={`/monitors/${monitorId}/edit`}>
              Edit
            </Link>
          </Button>
          <AlertDialog open={showDeleteConfirm} onOpenChange={setShowDeleteConfirm}>
            <AlertDialogTrigger asChild>
              <Button variant="destructive">
                Delete
              </Button>
            </AlertDialogTrigger>
            <AlertDialogContent>
              <AlertDialogHeader>
                <AlertDialogTitle>Delete Monitor</AlertDialogTitle>
                <AlertDialogDescription>
                  Are you sure you want to delete <strong>{monitor.name}</strong>? This action cannot be undone and all heartbeat data will be lost.
                </AlertDialogDescription>
              </AlertDialogHeader>
              <AlertDialogFooter>
                <AlertDialogCancel disabled={deleteMutation.isPending}>
                  Cancel
                </AlertDialogCancel>
                <AlertDialogAction
                  variant="destructive"
                  onClick={() => deleteMutation.mutate()}
                  disabled={deleteMutation.isPending}
                >
                  {deleteMutation.isPending ? 'Deleting...' : 'Delete'}
                </AlertDialogAction>
              </AlertDialogFooter>
            </AlertDialogContent>
          </AlertDialog>
        </div>
      </div>

      {/* Active Down Alert Banner */}
      {monitor.active && latestHeartbeat?.status === 0 && (
        <Alert variant="destructive">
          <AlertTriangle className="h-4 w-4" />
          <AlertTitle>
            Monitor is currently down ({formatRelativeTime(new Date(latestHeartbeat.time))})
          </AlertTitle>
          {latestHeartbeat.message && (
            <AlertDescription className="mt-1 font-mono text-xs break-words">
              {latestHeartbeat.message}
            </AlertDescription>
          )}
        </Alert>
      )}

      {/* Stats Grid */}
      <div className="grid grid-cols-1 gap-4 sm:grid-cols-2 lg:grid-cols-4">
        <Card>
          <CardContent className="p-5">
            <div className="flex items-center justify-between text-xs font-medium text-muted-foreground">
              <span>24h / 30d Uptime</span>
              <ShieldCheck className="h-4 w-4" />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span
                className={`text-2xl font-semibold tabular-nums ${
                  uptime24h && uptime24h.total_checks > 0
                    ? getUptimeColor(uptime24h.uptime_percentage)
                    : 'text-foreground'
                }`}
              >
                {uptime24h && uptime24h.total_checks > 0
                  ? `${uptime24h.uptime_percentage.toFixed(2)}%`
                  : '—'}
              </span>
              <span className="text-xs text-muted-foreground tabular-nums">
                / {uptime30d && uptime30d.total_checks > 0 ? `${uptime30d.uptime_percentage.toFixed(2)}%` : '—'}
              </span>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="p-5">
            <div className="flex items-center justify-between text-xs font-medium text-muted-foreground">
              <span>Selected Period Uptime</span>
              <Clock className="h-4 w-4" />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span
                className={`text-2xl font-semibold tabular-nums ${
                  periodStats.uptimePct !== null ? getUptimeColor(periodStats.uptimePct) : 'text-foreground'
                }`}
              >
                {periodStats.uptimePct !== null ? `${periodStats.uptimePct.toFixed(2)}%` : '—'}
              </span>
              <span className="text-xs text-muted-foreground tabular-nums">
                {periodStats.totalCountable} checks
              </span>
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="p-5">
            <div className="flex items-center justify-between text-xs font-medium text-muted-foreground">
              <span>Response Time</span>
              <Gauge className="h-4 w-4" />
            </div>
            <div className="mt-2">
              <span className="text-2xl font-semibold font-mono tabular-nums text-foreground">
                {periodStats.avgPing > 0 ? `${periodStats.avgPing.toFixed(0)}ms` : '—'}
              </span>
              {periodStats.avgPing > 0 && (
                <p className="mt-0.5 text-xs text-muted-foreground font-mono tabular-nums">
                  min {periodStats.minPing}ms · max {periodStats.maxPing}ms
                </p>
              )}
            </div>
          </CardContent>
        </Card>

        <Card>
          <CardContent className="p-5">
            <div className="flex items-center justify-between text-xs font-medium text-muted-foreground">
              <span>Interval / Timeout</span>
              <Timer className="h-4 w-4" />
            </div>
            <div className="mt-2 flex items-baseline gap-2">
              <span className="text-2xl font-semibold tabular-nums text-foreground">
                {monitor.interval}s
              </span>
              <span className="text-xs text-muted-foreground tabular-nums">
                timeout {monitor.timeout}s
              </span>
            </div>
          </CardContent>
        </Card>
      </div>

      {/* Live Heartbeat Status Strip */}
      {stripHeartbeats.length > 0 && (
        <Card>
          <CardContent className="p-5">
            <div className="flex items-center justify-between mb-3">
              <span className="text-sm font-medium text-foreground">
                Recent Check History
              </span>
              <span className="text-xs text-muted-foreground">
                Last {stripHeartbeats.length} checks (oldest → newest)
              </span>
            </div>
            <div className="flex items-center gap-[3px] h-8">
              {stripHeartbeats.map((hb, idx) => {
                const st = STATUS_COLORS[hb.status as keyof typeof STATUS_COLORS] ?? STATUS_COLORS[2];
                const t = new Date(hb.time).toLocaleString();
                const tip = `${st.label} · ${hb.ping}ms · ${t}${hb.message ? `\n${hb.message}` : ''}`;
                return (
                  <div
                    key={hb.id || idx}
                    className={`flex-1 h-full rounded-sm transition-opacity hover:opacity-75 ${st.dot}`}
                    title={tip}
                  />
                );
              })}
            </div>
          </CardContent>
        </Card>
      )}

      {/* Response Time Chart */}
      <div>
        <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 mb-4">
          <h2 className="text-lg font-medium text-foreground">
            Response Time
            <span className="ml-2 text-sm font-normal text-muted-foreground">
              {mergedHeartbeats.length} checks
            </span>
          </h2>
          <PeriodSelector
            value={selectedPeriod}
            onChange={handlePeriodChange}
            customStart={customRange?.start}
            customEnd={customRange?.end}
          />
        </div>

        {mergedHeartbeats.length > 0 && (
          <Card className="mb-6">
            <CardContent className="p-6">
              <HeartbeatChart heartbeats={mergedHeartbeats} height={300} />
            </CardContent>
          </Card>
        )}

        {/* Heartbeat List */}
        <Card>
          <CardContent className="p-0">
            <div className="px-6 py-4 border-b border-border flex items-center justify-between">
              <h3 className="text-base font-semibold text-foreground">
                Recent Checks
                <span className="ml-2 text-sm font-normal text-muted-foreground">
                  Last 20 heartbeats (click a row for details)
                </span>
              </h3>
            </div>
            {isLoadingHeartbeats ? (
              <div className="p-6 space-y-3">
                <Skeleton className="h-8 w-full" />
                <Skeleton className="h-8 w-full" />
                <Skeleton className="h-8 w-full" />
              </div>
            ) : mergedHeartbeats.length > 0 ? (
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead className="w-8" />
                    <TableHead className="px-4">Status</TableHead>
                    <TableHead className="px-4">Response Time</TableHead>
                    <TableHead className="px-4">Message</TableHead>
                    <TableHead className="px-4">Time</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {mergedHeartbeats.slice(0, 20).map((heartbeat: Heartbeat, idx) => {
                    const status = STATUS_COLORS[heartbeat.status as keyof typeof STATUS_COLORS] ?? STATUS_COLORS[2];
                    const hbBadgeVariant = STATUS_BADGE_VARIANT[heartbeat.status as keyof typeof STATUS_BADGE_VARIANT] ?? 'secondary';
                    const heartbeatDate = new Date(heartbeat.time);
                    const rowKey = `${heartbeat.id}-${idx}`;
                    const isExpanded = expandedRowKey === rowKey;

                    return (
                      <Fragment key={rowKey}>
                        <TableRow
                          className="cursor-pointer hover:bg-muted/50"
                          onClick={() => setExpandedRowKey(isExpanded ? null : rowKey)}
                        >
                          <TableCell className="pl-4 pr-0 w-8 text-muted-foreground">
                            {isExpanded ? (
                              <ChevronDown className="h-4 w-4" />
                            ) : (
                              <ChevronRight className="h-4 w-4" />
                            )}
                          </TableCell>
                          <TableCell className="px-4 py-3.5">
                            <div className="flex items-center gap-2">
                              <div className={`w-2 h-2 rounded-full ${status.dot}`} />
                              <Badge
                                variant={hbBadgeVariant}
                                className={`${status.bg} ${status.text}`}
                              >
                                {status.label}
                              </Badge>
                            </div>
                          </TableCell>
                          <TableCell className="px-4 py-3.5">
                            <div className="flex items-center gap-2">
                              <span className="text-sm font-mono font-semibold tabular-nums text-foreground">
                                {heartbeat.ping}ms
                              </span>
                              {heartbeat.ping < 100 && (
                                <span className="text-xs text-green-500">&#x25CF;</span>
                              )}
                              {heartbeat.ping >= 100 && heartbeat.ping < 500 && (
                                <span className="text-xs text-yellow-500">&#x25CF;</span>
                              )}
                              {heartbeat.ping >= 500 && (
                                <span className="text-xs text-red-500">&#x25CF;</span>
                              )}
                            </div>
                          </TableCell>
                          <TableCell
                            className="px-4 py-3.5 text-sm text-muted-foreground max-w-md truncate"
                            title={heartbeat.message}
                          >
                            {heartbeat.message || (
                              <span className="italic opacity-60">No message</span>
                            )}
                          </TableCell>
                          <TableCell className="px-4 py-3.5">
                            <div className="flex flex-col">
                              <span className="text-sm text-foreground font-medium">
                                {formatRelativeTime(heartbeatDate)}
                              </span>
                              <span className="text-xs text-muted-foreground">
                                {heartbeatDate.toLocaleTimeString()}
                              </span>
                            </div>
                          </TableCell>
                        </TableRow>
                        {isExpanded && (
                          <TableRow className="bg-muted/30 hover:bg-muted/30">
                            <TableCell colSpan={5} className="px-6 py-4">
                              <div className="space-y-2 text-xs">
                                <div>
                                  <span className="font-semibold text-foreground">Timestamp: </span>
                                  <span className="font-mono text-muted-foreground">
                                    {heartbeatDate.toLocaleString()}
                                  </span>
                                </div>
                                <div>
                                  <span className="font-semibold text-foreground">Full message: </span>
                                  <span className="font-mono text-muted-foreground break-words whitespace-pre-wrap">
                                    {heartbeat.message || 'No message'}
                                  </span>
                                </div>
                              </div>
                            </TableCell>
                          </TableRow>
                        )}
                      </Fragment>
                    );
                  })}
                </TableBody>
              </Table>
            ) : (
              <div className="text-center py-8">
                <p className="text-sm text-muted-foreground">No heartbeats yet</p>
              </div>
            )}
          </CardContent>
        </Card>
      </div>

      {/* Page Change Snapshots */}
      {monitor.type === 'page_change' && (
        <Card>
          <CardContent className="p-6 space-y-4">
            <h3 className="text-base font-semibold text-foreground">Visual Snapshots</h3>
            {snapshots.length === 0 ? (
              <p className="text-sm text-muted-foreground">No snapshots captured yet.</p>
            ) : (
              <div className="grid grid-cols-1 md:grid-cols-2 gap-4">
                {snapshots.map((snap) => (
                  <div
                    key={snap.id}
                    className="rounded-lg border border-border p-4 space-y-3"
                  >
                    <div className="flex items-center justify-between gap-2">
                      <span className="text-xs text-muted-foreground">
                        {new Date(snap.created_at).toLocaleString()}
                      </span>
                      {snap.is_baseline && (
                        <Badge variant="secondary">Baseline</Badge>
                      )}
                    </div>
                    <div className="grid grid-cols-4 gap-2 text-center text-xs">
                      <div>
                        <div className="text-muted-foreground">Total</div>
                        <div className="font-semibold tabular-nums">{(snap.change_score * 100).toFixed(1)}%</div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">Image</div>
                        <div className="font-semibold tabular-nums">{(snap.image_score * 100).toFixed(1)}%</div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">HTML</div>
                        <div className="font-semibold tabular-nums">{(snap.html_score * 100).toFixed(1)}%</div>
                      </div>
                      <div>
                        <div className="text-muted-foreground">Runtime</div>
                        <div className="font-semibold tabular-nums">{(snap.runtime_score * 100).toFixed(1)}%</div>
                      </div>
                    </div>
                    <div className="flex flex-wrap gap-2">
                      {snap.screenshot_path && (
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() => setPreviewSnapshot({ snapshot: snap, type: 'screenshot' })}
                        >
                          Current
                        </Button>
                      )}
                      {snap.diff_path && (
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() => setPreviewSnapshot({ snapshot: snap, type: 'diff' })}
                        >
                          Diff
                        </Button>
                      )}
                      {snap.baseline_path && (
                        <Button
                          variant="outline"
                          size="sm"
                          onClick={() => setPreviewSnapshot({ snapshot: snap, type: 'baseline' })}
                        >
                          Baseline
                        </Button>
                      )}
                    </div>
                  </div>
                ))}
              </div>
            )}
          </CardContent>
        </Card>
      )}

      <Dialog
        open={previewSnapshot !== null}
        onOpenChange={(open) => {
          if (!open) setPreviewSnapshot(null);
        }}
      >
        <DialogContent className="sm:max-w-4xl max-h-[90vh] overflow-y-auto">
          <DialogHeader>
            <DialogTitle className="capitalize">
              {previewSnapshot?.type} Snapshot
            </DialogTitle>
          </DialogHeader>
          {previewSnapshot && (
            // eslint-disable-next-line @next/next/no-img-element
            <img
              src={apiClient.getScreenshotUrl(
                monitorId,
                previewSnapshot.snapshot.id,
                previewSnapshot.type
              )}
              alt={`${previewSnapshot.type} snapshot`}
              className="w-full rounded-md border border-border"
            />
          )}
        </DialogContent>
      </Dialog>
    </div>
  );
}
