"use client";

import { useMemo, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import { apiClient, MonitorWithStatus } from '@/lib/api';
import Link from 'next/link';
import { useMonitorHeartbeats } from '@/hooks/useMonitorHeartbeats';
import { Card, CardContent } from '@/components/ui/card';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Input } from '@/components/ui/input';
import { Skeleton } from '@/components/ui/skeleton';
import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { cn } from '@/lib/utils';
import {
  Activity,
  AlertTriangle,
  CheckCircle2,
  PauseCircle,
  Plus,
  Search,
  FileText,
  X,
} from 'lucide-react';

type StatusFilter = 'all' | 'up' | 'down' | 'paused';

const STATUS_META = {
  0: {
    label: 'Down',
    dot: 'bg-red-500',
    badge: 'bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-300',
  },
  1: {
    label: 'Up',
    dot: 'bg-green-500',
    badge: 'bg-green-100 text-green-800 dark:bg-green-900/30 dark:text-green-300',
  },
  2: {
    label: 'Pending',
    dot: 'bg-yellow-500',
    badge: 'bg-yellow-100 text-yellow-800 dark:bg-yellow-900/30 dark:text-yellow-300',
  },
  3: {
    label: 'Maintenance',
    dot: 'bg-blue-500',
    badge: 'bg-blue-100 text-blue-800 dark:bg-blue-900/30 dark:text-blue-300',
  },
};

function getUptimeColor(pct: number): string {
  if (pct >= 99.5) return 'text-green-600 dark:text-green-400';
  if (pct >= 95) return 'text-yellow-600 dark:text-yellow-400';
  return 'text-red-600 dark:text-red-400';
}

function getTypeLabel(type: string): string {
  const map: Record<string, string> = {
    http: 'HTTP',
    tcp: 'TCP',
    ping: 'Ping',
    dns: 'DNS',
    docker: 'Docker',
    page_change: 'Page Change',
  };
  return map[type] || type.toUpperCase();
}

export default function MonitorsPage() {
  const liveHeartbeats = useMonitorHeartbeats();
  const [statusFilter, setStatusFilter] = useState<StatusFilter>('all');
  const [typeFilter, setTypeFilter] = useState<string>('all');
  const [search, setSearch] = useState('');

  const { data: monitors = [], isLoading } = useQuery({
    queryKey: ['monitors'],
    queryFn: () => apiClient.getMonitors(),
    refetchInterval: 30000,
  });

  const { data: uptimeMap = {} } = useQuery({
    queryKey: ['monitors-uptime', '24h'],
    queryFn: () => apiClient.getAllMonitorsUptime('24h'),
    refetchInterval: 60000,
  });

  const getEffectiveStatus = (m: MonitorWithStatus) =>
    liveHeartbeats.get(m.id)?.status ?? m.last_heartbeat?.status ?? 2;

  const getEffectivePing = (m: MonitorWithStatus) =>
    liveHeartbeats.get(m.id)?.ping ?? m.last_heartbeat?.ping;

  const getEffectiveMessage = (m: MonitorWithStatus) =>
    liveHeartbeats.get(m.id)?.message ?? m.last_heartbeat?.message ?? '';

  const stats = useMemo(() => {
    let up = 0;
    let down = 0;
    let paused = 0;
    const downList: MonitorWithStatus[] = [];

    for (const m of monitors) {
      if (!m.active) {
        paused++;
        continue;
      }
      const status = liveHeartbeats.get(m.id)?.status ?? m.last_heartbeat?.status ?? 2;
      if (status === 1) up++;
      else if (status === 0) {
        down++;
        downList.push(m);
      }
    }

    return { total: monitors.length, up, down, paused, downList };
  }, [monitors, liveHeartbeats]);

  const availableTypes = useMemo(() => {
    const set = new Set(monitors.map((m) => m.type));
    return Array.from(set).sort();
  }, [monitors]);

  const filteredMonitors = useMemo(() => {
    const q = search.trim().toLowerCase();
    return monitors
      .filter((m) => {
        if (typeFilter !== 'all' && m.type !== typeFilter) return false;
        if (statusFilter === 'paused' && m.active) return false;
        if (statusFilter === 'up' && (!m.active || getEffectiveStatus(m) !== 1)) return false;
        if (statusFilter === 'down' && (!m.active || getEffectiveStatus(m) !== 0)) return false;
        if (q && !m.name.toLowerCase().includes(q) && !m.url.toLowerCase().includes(q)) {
          return false;
        }
        return true;
      })
      .sort((a, b) => {
        const rank = (m: MonitorWithStatus) => {
          if (!m.active) return 4;
          const s = getEffectiveStatus(m);
          if (s === 0) return 0;
          if (s === 2) return 1;
          if (s === 1) return 2;
          return 3;
        };
        const ra = rank(a);
        const rb = rank(b);
        if (ra !== rb) return ra - rb;
        return a.name.localeCompare(b.name);
      });
  // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [monitors, liveHeartbeats, statusFilter, typeFilter, search]);

  const hasFilters = statusFilter !== 'all' || typeFilter !== 'all' || search.trim() !== '';

  const clearFilters = () => {
    setStatusFilter('all');
    setTypeFilter('all');
    setSearch('');
  };

  return (
    <div className="space-y-6">
      {/* Header */}
      <div className="sm:flex sm:items-center sm:justify-between">
        <div>
          <h1 className="text-2xl font-semibold text-foreground">
            Dashboard
          </h1>
          <p className="mt-1 text-sm text-muted-foreground">
            Live overview of all your monitors
          </p>
        </div>
        <div className="mt-4 sm:mt-0">
          <Button asChild>
            <Link href="/monitors/new">
              <Plus className="mr-1.5 h-4 w-4" />
              Add Monitor
            </Link>
          </Button>
        </div>
      </div>

      {isLoading ? (
        <div className="space-y-6">
          <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
            {[...Array(4)].map((_, i) => (
              <Card key={i}>
                <CardContent className="p-5">
                  <Skeleton className="h-4 w-24 mb-2" />
                  <Skeleton className="h-8 w-16" />
                </CardContent>
              </Card>
            ))}
          </div>
          <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
            {[...Array(6)].map((_, i) => (
              <Skeleton key={i} className="h-36 w-full rounded-xl" />
            ))}
          </div>
        </div>
      ) : monitors.length === 0 ? (
        <Card className="text-center py-12">
          <CardContent>
            <FileText className="mx-auto h-12 w-12 text-muted-foreground" />
            <h3 className="mt-3 text-base font-semibold text-foreground">
              No monitors yet
            </h3>
            <p className="mt-1 text-sm text-muted-foreground">
              Get started by creating your first monitor to track uptime and latency.
            </p>
            <div className="mt-6">
              <Button asChild>
                <Link href="/monitors/new">
                  <Plus className="mr-1.5 h-4 w-4" />
                  New Monitor
                </Link>
              </Button>
            </div>
          </CardContent>
        </Card>
      ) : (
        <>
          {/* Interactive KPI Filter Cards */}
          <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
            <button
              type="button"
              onClick={() => setStatusFilter('all')}
              className="text-left focus:outline-none"
            >
              <Card
                className={cn(
                  "transition-all hover:border-primary/40",
                  statusFilter === 'all' && "ring-2 ring-primary/50 border-primary/50"
                )}
              >
                <CardContent className="p-5 flex items-center justify-between">
                  <div>
                    <dt className="text-xs font-medium text-muted-foreground uppercase tracking-wide">
                      Total
                    </dt>
                    <dd className="mt-1 text-3xl font-semibold tabular-nums text-foreground">
                      {stats.total}
                    </dd>
                  </div>
                  <Activity className="h-6 w-6 text-muted-foreground" />
                </CardContent>
              </Card>
            </button>

            <button
              type="button"
              onClick={() => setStatusFilter(statusFilter === 'up' ? 'all' : 'up')}
              className="text-left focus:outline-none"
            >
              <Card
                className={cn(
                  "transition-all hover:border-green-500/40",
                  statusFilter === 'up' && "ring-2 ring-green-500/50 border-green-500/50"
                )}
              >
                <CardContent className="p-5 flex items-center justify-between">
                  <div>
                    <dt className="text-xs font-medium text-muted-foreground uppercase tracking-wide">
                      Up
                    </dt>
                    <dd className="mt-1 text-3xl font-semibold tabular-nums text-green-600 dark:text-green-400">
                      {stats.up}
                    </dd>
                  </div>
                  <CheckCircle2 className="h-6 w-6 text-green-600 dark:text-green-400" />
                </CardContent>
              </Card>
            </button>

            <button
              type="button"
              onClick={() => setStatusFilter(statusFilter === 'down' ? 'all' : 'down')}
              className="text-left focus:outline-none"
            >
              <Card
                className={cn(
                  "transition-all hover:border-red-500/40",
                  statusFilter === 'down' && "ring-2 ring-red-500/50 border-red-500/50",
                  stats.down > 0 && statusFilter !== 'down' && "border-red-500/40"
                )}
              >
                <CardContent className="p-5 flex items-center justify-between">
                  <div>
                    <dt className="text-xs font-medium text-muted-foreground uppercase tracking-wide">
                      Down
                    </dt>
                    <dd className="mt-1 text-3xl font-semibold tabular-nums text-red-600 dark:text-red-400">
                      {stats.down}
                    </dd>
                  </div>
                  <AlertTriangle
                    className={cn(
                      "h-6 w-6",
                      stats.down > 0 ? "text-red-600 dark:text-red-400" : "text-muted-foreground"
                    )}
                  />
                </CardContent>
              </Card>
            </button>

            <button
              type="button"
              onClick={() => setStatusFilter(statusFilter === 'paused' ? 'all' : 'paused')}
              className="text-left focus:outline-none"
            >
              <Card
                className={cn(
                  "transition-all hover:border-primary/40",
                  statusFilter === 'paused' && "ring-2 ring-primary/50 border-primary/50"
                )}
              >
                <CardContent className="p-5 flex items-center justify-between">
                  <div>
                    <dt className="text-xs font-medium text-muted-foreground uppercase tracking-wide">
                      Paused
                    </dt>
                    <dd className="mt-1 text-3xl font-semibold tabular-nums text-muted-foreground">
                      {stats.paused}
                    </dd>
                  </div>
                  <PauseCircle className="h-6 w-6 text-muted-foreground" />
                </CardContent>
              </Card>
            </button>
          </div>

          {/* Active Outage Banner */}
          {stats.downList.length > 0 && (
            <Alert variant="destructive">
              <AlertTriangle className="h-4 w-4" />
              <AlertTitle>
                {stats.downList.length === 1
                  ? '1 monitor is currently down'
                  : `${stats.downList.length} monitors are currently down`}
              </AlertTitle>
              <AlertDescription>
                <ul className="mt-2 space-y-1">
                  {stats.downList.map((m) => (
                    <li key={m.id} className="flex flex-wrap items-center gap-x-2 text-sm">
                      <Link href={`/monitors/${m.id}`} className="font-semibold underline hover:no-underline">
                        {m.name}
                      </Link>
                      {getEffectiveMessage(m) && (
                        <span className="opacity-90 truncate max-w-xl">
                          — {getEffectiveMessage(m)}
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              </AlertDescription>
            </Alert>
          )}

          {/* Filter Toolbar */}
          <div className="flex flex-col sm:flex-row gap-3 items-stretch sm:items-center justify-between">
            <div className="flex flex-col sm:flex-row gap-2 flex-1 max-w-xl">
              <div className="relative flex-1">
                <Search className="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground pointer-events-none" />
                <Input
                  type="search"
                  placeholder="Filter by name or target..."
                  value={search}
                  onChange={(e) => setSearch(e.target.value)}
                  className="pl-9"
                />
              </div>
              <select
                value={typeFilter}
                onChange={(e) => setTypeFilter(e.target.value)}
                aria-label="Filter by monitor type"
                className="flex h-9 rounded-lg border border-input bg-background px-3 py-1 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
              >
                <option value="all">All types</option>
                {availableTypes.map((t) => (
                  <option key={t} value={t}>
                    {getTypeLabel(t)}
                  </option>
                ))}
              </select>
            </div>

            <div className="flex items-center gap-2 text-xs text-muted-foreground">
              <span>
                Showing {filteredMonitors.length} of {monitors.length}
              </span>
              {hasFilters && (
                <Button variant="ghost" size="sm" onClick={clearFilters} className="h-7 px-2 text-xs">
                  <X className="mr-1 h-3 w-3" />
                  Clear
                </Button>
              )}
            </div>
          </div>

          {/* Monitor Grid */}
          {filteredMonitors.length === 0 ? (
            <Card className="text-center py-10">
              <CardContent>
                <p className="text-sm text-muted-foreground">
                  No monitors match your current filters.
                </p>
                <Button variant="link" onClick={clearFilters} className="mt-2">
                  Clear filters
                </Button>
              </CardContent>
            </Card>
          ) : (
            <div className="grid grid-cols-1 md:grid-cols-2 xl:grid-cols-3 gap-4">
              {filteredMonitors.map((monitor) => {
                const status = getEffectiveStatus(monitor);
                const statusMeta = STATUS_META[status as keyof typeof STATUS_META] ?? STATUS_META[2];
                const ping = getEffectivePing(monitor);
                const uptime = uptimeMap[monitor.id];
                const message = getEffectiveMessage(monitor);
                const isDown = monitor.active && status === 0;

                return (
                  <Link key={monitor.id} href={`/monitors/${monitor.id}`} className="block group">
                    <Card
                      className={cn(
                        "h-full transition-all hover:border-primary/50 hover:shadow-sm",
                        isDown && "border-red-500/40",
                        !monitor.active && "opacity-75"
                      )}
                    >
                      <CardContent className="p-5 flex flex-col h-full justify-between gap-4">
                        <div>
                          <div className="flex items-start justify-between gap-2">
                            <div className="flex items-center gap-2 min-w-0">
                              <span className="relative flex h-2.5 w-2.5 flex-shrink-0">
                                {isDown && (
                                  <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-red-500 opacity-75" />
                                )}
                                <span
                                  className={cn(
                                    "relative inline-flex h-2.5 w-2.5 rounded-full",
                                    statusMeta.dot
                                  )}
                                />
                              </span>
                              <h3 className="font-semibold text-foreground truncate group-hover:text-primary transition-colors">
                                {monitor.name}
                              </h3>
                            </div>
                            <div className="flex items-center gap-1.5 flex-shrink-0">
                              {!monitor.active && (
                                <Badge variant="outline" className="text-[10px]">
                                  Paused
                                </Badge>
                              )}
                              <Badge className={cn("text-[10px]", statusMeta.badge)}>
                                {statusMeta.label}
                              </Badge>
                            </div>
                          </div>

                          <div className="mt-2 flex items-center gap-2 min-w-0">
                            <span className="rounded bg-muted px-1.5 py-0.5 text-[10px] font-medium uppercase text-muted-foreground flex-shrink-0">
                              {getTypeLabel(monitor.type)}
                            </span>
                            <span className="text-xs text-muted-foreground truncate">
                              {monitor.url}
                            </span>
                          </div>

                          {isDown && message && (
                            <p className="mt-2 text-xs text-red-600 dark:text-red-400 line-clamp-1">
                              {message}
                            </p>
                          )}
                        </div>

                        <div className="grid grid-cols-3 gap-2 border-t border-border pt-3 text-center">
                          <div>
                            <div className="text-[10px] uppercase tracking-wide text-muted-foreground">
                              24h Uptime
                            </div>
                            <div
                              className={cn(
                                "mt-0.5 text-sm font-semibold tabular-nums",
                                uptime && uptime.total_checks > 0
                                  ? getUptimeColor(uptime.uptime_percentage)
                                  : "text-muted-foreground"
                              )}
                            >
                              {uptime && uptime.total_checks > 0
                                ? `${uptime.uptime_percentage.toFixed(2)}%`
                                : '—'}
                            </div>
                          </div>
                          <div>
                            <div className="text-[10px] uppercase tracking-wide text-muted-foreground">
                              Ping
                            </div>
                            <div className="mt-0.5 text-sm font-semibold font-mono tabular-nums text-foreground">
                              {ping !== undefined && monitor.active ? `${ping}ms` : '—'}
                            </div>
                          </div>
                          <div>
                            <div className="text-[10px] uppercase tracking-wide text-muted-foreground">
                              Interval
                            </div>
                            <div className="mt-0.5 text-sm font-semibold tabular-nums text-foreground">
                              {monitor.interval}s
                            </div>
                          </div>
                        </div>
                      </CardContent>
                    </Card>
                  </Link>
                );
              })}
            </div>
          )}
        </>
      )}
    </div>
  );
}
