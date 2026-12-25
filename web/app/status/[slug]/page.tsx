'use client';

import { useState, useEffect, useCallback } from 'react';
import { useParams } from 'next/navigation';
import { apiClient, MonitorWithStatus, PublicStatusPage, Heartbeat } from '@/lib/api';
import HeartbeatChart from '@/components/monitors/HeartbeatChart';
import { Card, CardContent } from '@/components/ui/card';
import { Badge } from '@/components/ui/badge';
import { Input } from '@/components/ui/input';
import { Button } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog';
import { Moon, RefreshCw, Sun } from 'lucide-react';

export default function PublicStatusPageComponent() {
  const params = useParams();
  const slug = params.slug as string;

  const [data, setData] = useState<PublicStatusPage | null>(null);
  const [loading, setLoading] = useState(true);
  const [refreshing, setRefreshing] = useState(false);
  const [lastUpdated, setLastUpdated] = useState<Date | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [password, setPassword] = useState('');
  const [unlockedPassword, setUnlockedPassword] = useState<string | undefined>(undefined);
  const [showPasswordPrompt, setShowPasswordPrompt] = useState(false);
  const [themeOverride, setThemeOverride] = useState<'light' | 'dark' | null>(null);
  const [selectedMonitor, setSelectedMonitor] = useState<MonitorWithStatus | null>(null);
  const [chartHeartbeats, setChartHeartbeats] = useState<Record<number, Heartbeat[]>>({});
  const [loadingChart, setLoadingChart] = useState(false);

  const loadStatusPage = useCallback(async (pwd?: string, silent = false) => {
    try {
      if (silent) {
        setRefreshing(true);
      } else {
        setLoading(true);
      }
      setError(null);
      const statusPage = await apiClient.getPublicStatusPage(slug, pwd);
      setData(statusPage);
      setUnlockedPassword(pwd);
      setLastUpdated(new Date());
      setShowPasswordPrompt(false);
    } catch (err: any) {
      console.error('Failed to load status page:', err);
      if (err.status === 401) {
        setShowPasswordPrompt(true);
        if (pwd !== undefined) {
          setError('Incorrect password. Please try again.');
        } else {
          setError('This status page is password protected');
        }
      } else if (!silent) {
        setError(err.message || 'Failed to load status page');
      }
    } finally {
      setLoading(false);
      setRefreshing(false);
    }
  }, [slug]);

  useEffect(() => {
    loadStatusPage();
  }, [loadStatusPage]);

  // Auto-refresh every 60 seconds when unlocked
  useEffect(() => {
    if (!data || showPasswordPrompt) return;
    const timer = setInterval(() => {
      loadStatusPage(unlockedPassword, true);
    }, 60000);
    return () => clearInterval(timer);
  }, [data, showPasswordPrompt, unlockedPassword, loadStatusPage]);

  function handlePasswordSubmit(e: React.FormEvent) {
    e.preventDefault();
    loadStatusPage(password);
  }

  function getStatusColor(status: number) {
    switch (status) {
      case 1: return 'bg-green-500';
      case 0: return 'bg-red-500';
      case 3: return 'bg-yellow-500';
      default: return 'bg-gray-500';
    }
  }

  function getStatusText(status: number) {
    switch (status) {
      case 1: return 'Operational';
      case 0: return 'Down';
      case 3: return 'Maintenance';
      case 2: return 'Pending';
      default: return 'Unknown';
    }
  }

  function getOverallStatus() {
    if (!data?.monitors.length) return { text: 'No monitors', color: 'text-gray-500' };

    const downCount = data.monitors.filter(m => m.last_heartbeat?.status === 0).length;
    const hasMaintenance = data.monitors.some(m => m.last_heartbeat?.status === 3);

    if (downCount === data.monitors.length) {
      return { text: 'Major Outage', color: 'text-red-600 dark:text-red-400' };
    }
    if (downCount > 0) {
      return { text: 'Partial Outage', color: 'text-red-600 dark:text-red-400' };
    }
    if (hasMaintenance) {
      return { text: 'Under Maintenance', color: 'text-yellow-600 dark:text-yellow-400' };
    }
    return { text: 'All Systems Operational', color: 'text-green-600 dark:text-green-400' };
  }

  function getIncidentStyle(style: string) {
    switch (style) {
      case 'info': return 'bg-blue-50 border-blue-200 text-blue-900';
      case 'warning': return 'bg-yellow-50 border-yellow-200 text-yellow-900';
      case 'danger': return 'bg-red-50 border-red-200 text-red-900';
      case 'success': return 'bg-green-50 border-green-200 text-green-900';
      default: return 'bg-gray-50 border-gray-200 text-gray-900';
    }
  }

  function getHistoryColor(status: number) {
    switch (status) {
      case 1: return 'bg-green-500';
      case 0: return 'bg-red-500';
      case 3: return 'bg-yellow-500';
      case 2: return 'bg-yellow-400';
      default: return isDark ? 'bg-gray-700' : 'bg-gray-200';
    }
  }

  function calculateHistoryUptime(monitor: MonitorWithStatus): number | null {
    if (!monitor.history || monitor.history.length === 0) return null;
    const known = monitor.history.filter(b => b.status === 0 || b.status === 1);
    if (known.length === 0) return null;
    const up = known.filter(b => b.status === 1).length;
    return (up / known.length) * 100;
  }

  function formatHistoryLabel(start: string, intervalSeconds: number, status: number) {
    const startDate = new Date(start);
    const endDate = new Date(startDate.getTime() + intervalSeconds * 1000);
    const timeRange = `${startDate.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })} - ${endDate.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}`;
    return `${getStatusText(status)} · ${timeRange}`;
  }

  function handleMonitorClick(monitor: MonitorWithStatus) {
    setSelectedMonitor(monitor);
    if (!chartHeartbeats[monitor.id]) {
      setLoadingChart(true);
      apiClient.getPublicStatusPageHeartbeats(slug, monitor.id, { period: '1h' }, unlockedPassword)
        .then((heartbeats) => {
          setChartHeartbeats((prev) => ({ ...prev, [monitor.id]: heartbeats }));
        })
        .catch((err: any) => {
          console.error('Failed to load public heartbeats:', err);
        })
        .finally(() => setLoadingChart(false));
    }
  }

  if (showPasswordPrompt) {
    return (
      <div className="min-h-screen flex items-center justify-center bg-gray-50">
        <Card className="max-w-md w-full mx-4">
          <CardContent className="p-8">
            <h2 className="text-2xl font-bold text-gray-900 mb-4">Password Required</h2>
            <p className="text-gray-600 mb-6">This status page is password protected.</p>
            <form onSubmit={handlePasswordSubmit} className="space-y-4">
              <div className="space-y-2">
                <label className="block text-sm font-medium text-gray-700">
                  Password
                </label>
                <Input
                  type="password"
                  value={password}
                  onChange={(e) => setPassword(e.target.value)}
                  required
                />
              </div>
              {error && error !== 'This status page is password protected' && (
                <div className="text-red-600 text-sm">{error}</div>
              )}
              <Button type="submit" className="w-full">
                Access Status Page
              </Button>
            </form>
          </CardContent>
        </Card>
      </div>
    );
  }

  if (error && !loading) {
    return (
      <div className="min-h-screen flex items-center justify-center bg-gray-50">
        <Card className="border-red-200 bg-red-50">
          <CardContent className="p-4 text-red-700">
            {error || 'Status page not found'}
          </CardContent>
        </Card>
      </div>
    );
  }

  const effectiveTheme = themeOverride ?? (data?.page.theme === 'dark' ? 'dark' : 'light');
  const isDark = effectiveTheme === 'dark';
  const bgClass = isDark ? 'bg-gray-900' : 'bg-gray-50';
  const textClass = isDark ? 'text-white' : 'text-gray-900';
  const mutedTextClass = isDark ? 'text-gray-400' : 'text-gray-600';
  const cardBgClass = isDark ? 'bg-gray-800' : 'bg-white';
  const borderClass = isDark ? 'border-gray-700' : 'border-gray-200';

  const overallStatus = data ? getOverallStatus() : { text: 'Loading status', color: mutedTextClass };
  const showSkeleton = loading && !data;

  // NOTE: This page uses custom CSS injection for status page theming.
  // The dangerouslySetInnerHTML usage is intentional and matches the original implementation
  // for admin-controlled custom CSS on status pages (sanitized server-side).
  const customCssContent = data?.page.custom_css || '';

  return (
    <div className={`min-h-screen ${bgClass} ${textClass} transition-colors`}>
      {data?.page.custom_css && (
        <style dangerouslySetInnerHTML={{ __html: customCssContent }} />
      )}

      <div className="absolute top-4 right-4 z-10 flex items-center gap-1">
        {data && (
          <Button
            variant="ghost"
            size="icon"
            onClick={() => loadStatusPage(unlockedPassword, true)}
            disabled={refreshing}
            title="Refresh status"
            aria-label="Refresh status"
            className={isDark ? 'text-gray-300 hover:bg-gray-800 hover:text-white' : 'text-gray-700 hover:bg-gray-200'}
          >
            <RefreshCw className={`h-4 w-4 ${refreshing ? 'animate-spin' : ''}`} />
          </Button>
        )}
        <Button
          variant="ghost"
          size="icon"
          onClick={() => setThemeOverride(isDark ? 'light' : 'dark')}
          title="Toggle theme"
          aria-label="Toggle theme"
          className={isDark ? 'text-gray-300 hover:bg-gray-800 hover:text-white' : 'text-gray-700 hover:bg-gray-200'}
        >
          {isDark ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </Button>
      </div>

      <div className="max-w-4xl mx-auto px-4 py-8">
        <div className="text-center mb-12">
          {showSkeleton ? (
            <div className="flex flex-col items-center gap-3">
              <Skeleton className={`h-10 w-64 ${isDark ? 'bg-gray-700' : ''}`} />
              <Skeleton className={`h-4 w-80 ${isDark ? 'bg-gray-700' : ''}`} />
              <Skeleton className={`h-6 w-48 ${isDark ? 'bg-gray-700' : ''}`} />
            </div>
          ) : (
            <>
              <h1 className="text-4xl font-bold mb-2">{data?.page.title}</h1>
              {data?.page.description && (
                <p className={`text-lg ${mutedTextClass}`}>{data.page.description}</p>
              )}
              <div className={`mt-4 text-2xl font-semibold ${overallStatus.color}`}>
                {overallStatus.text}
              </div>
            </>
          )}
        </div>

        {data?.incidents && data.incidents.length > 0 && (
          <div className="mb-8 space-y-4">
            <h2 className="text-xl font-semibold mb-4">Incidents</h2>
            {data.incidents.map((incident) => (
              <div
                key={incident.id}
                className={`border rounded-lg p-4 ${getIncidentStyle(incident.style)}`}
              >
                <div className="flex items-start justify-between">
                  <div className="flex-1">
                    <h3 className="font-semibold">{incident.title}</h3>
                    <p className="mt-2 text-sm whitespace-pre-wrap">{incident.content}</p>
                    <p className="mt-2 text-xs opacity-75">
                      {new Date(incident.created_at).toLocaleString()}
                    </p>
                  </div>
                  {incident.pin && (
                    <Badge variant="secondary" className="ml-4">
                      Pinned
                    </Badge>
                  )}
                </div>
              </div>
            ))}
          </div>
        )}

        <div className="space-y-4">
          <h2 className="text-xl font-semibold mb-4">Services</h2>
          {showSkeleton ? (
            <div className="grid gap-4">
              {Array.from({ length: 3 }).map((_, index) => (
                <div
                  key={`skeleton-${index}`}
                  className={`${cardBgClass} border ${borderClass} rounded-lg p-4`}
                >
                  <div className="flex items-center justify-between">
                    <div className="flex items-center gap-3 flex-1">
                      <Skeleton className={`w-3 h-3 rounded-full ${isDark ? 'bg-gray-700' : ''}`} />
                      <div>
                        <Skeleton className={`h-4 w-40 ${isDark ? 'bg-gray-700' : ''}`} />
                        <Skeleton className={`mt-2 h-3 w-24 ${isDark ? 'bg-gray-700' : ''}`} />
                      </div>
                    </div>
                    <div className="text-right">
                      <Skeleton className={`h-4 w-24 ${isDark ? 'bg-gray-700' : ''}`} />
                      <Skeleton className={`mt-2 h-3 w-12 ${isDark ? 'bg-gray-700' : ''}`} />
                    </div>
                  </div>
                  <Skeleton className={`mt-4 h-10 ${isDark ? 'bg-gray-700' : ''}`} />
                </div>
              ))}
            </div>
          ) : data?.monitors.length === 0 ? (
            <div className={`${cardBgClass} border ${borderClass} rounded-lg p-8 text-center`}>
              <p className={mutedTextClass}>No monitors configured</p>
            </div>
          ) : (
            data?.monitors.map((monitor) => {
              const status = monitor.last_heartbeat?.status ?? 2;
              const statusColor = getStatusColor(status);
              const statusText = getStatusText(status);
              const uptime1h = calculateHistoryUptime(monitor);

              return (
                <div
                  key={monitor.id}
                  className={`${cardBgClass} border ${borderClass} rounded-lg p-4 hover:shadow-md transition-shadow`}
                >
                  <div className="flex items-center justify-between gap-4">
                    <div className="flex items-center gap-3 flex-1 min-w-0">
                      <div className={`w-3 h-3 rounded-full flex-shrink-0 ${statusColor}`} />
                      <div className="min-w-0">
                        <h3 className="font-semibold truncate">{monitor.name}</h3>
                        <p className={`text-sm ${mutedTextClass}`}>{monitor.type}</p>
                      </div>
                    </div>
                    <div className="text-right flex-shrink-0">
                      <div className="font-medium">{statusText}</div>
                      <div className={`text-xs ${mutedTextClass} tabular-nums`}>
                        {uptime1h !== null ? `${uptime1h.toFixed(1)}% (1h)` : ''}
                        {uptime1h !== null && monitor.last_heartbeat ? ' · ' : ''}
                        {monitor.last_heartbeat ? `${monitor.last_heartbeat.ping}ms` : ''}
                      </div>
                    </div>
                  </div>
                  {monitor.last_heartbeat?.message && status === 0 && (
                    <div className="mt-2 text-sm text-red-500">
                      {monitor.last_heartbeat.message}
                    </div>
                  )}
                  {monitor.history && monitor.history.length > 0 && (
                    <div className="mt-4">
                      <div className={`flex items-center justify-between text-xs ${mutedTextClass} mb-2`}>
                        <span>Last hour</span>
                        <span>Click bar timeline for chart</span>
                      </div>
                      <div
                        role="button"
                        tabIndex={0}
                        onClick={() => handleMonitorClick(monitor)}
                        onKeyDown={(e) => {
                          if (e.key === 'Enter' || e.key === ' ') {
                            e.preventDefault();
                            handleMonitorClick(monitor);
                          }
                        }}
                        className={`cursor-pointer rounded-md ${isDark ? 'bg-gray-900/40' : 'bg-gray-100'} p-2`}
                      >
                        <div className="flex gap-[2px] items-end w-full">
                          {monitor.history.map((bucket, index) => {
                            const intervalSeconds = monitor.interval > 0 ? Math.max(60, monitor.interval) : 60;
                            return (
                              <div
                                key={`${monitor.id}-${index}`}
                                className={`min-w-[3px] flex-1 h-12 rounded-sm ${getHistoryColor(bucket.status)}`}
                                title={formatHistoryLabel(bucket.start, intervalSeconds, bucket.status)}
                              />
                            );
                          })}
                        </div>
                      </div>
                    </div>
                  )}
                </div>
              );
            })
          )}
        </div>

        {data?.page.show_powered_by && (
          <div className={`mt-12 text-center text-sm ${mutedTextClass}`}>
            Powered by <a href="https://github.com/fuomag9/uptime-kabomba" className="underline hover:no-underline">Uptime Kabomba</a>
          </div>
        )}

        {lastUpdated && (
          <div className={`mt-4 text-center text-xs ${mutedTextClass}`}>
            Last updated: {lastUpdated.toLocaleString()} · Auto-refreshes every 60s
          </div>
        )}
      </div>

      <Dialog open={selectedMonitor !== null} onOpenChange={(open) => { if (!open) setSelectedMonitor(null); }}>
        <DialogContent className={`sm:max-w-3xl ${cardBgClass} ${borderClass}`}>
          <DialogHeader>
            <DialogTitle className={textClass}>{selectedMonitor?.name}</DialogTitle>
            <p className={`text-sm ${mutedTextClass}`}>Status timeline (last hour)</p>
          </DialogHeader>

          <div className="mt-2">
            {loadingChart ? (
              <div className={`flex items-center justify-center h-[240px] ${isDark ? 'bg-gray-900/40' : 'bg-gray-100'} rounded-lg`}>
                <span className={mutedTextClass}>Loading chart...</span>
              </div>
            ) : (
              selectedMonitor && (
                <HeartbeatChart
                  heartbeats={(chartHeartbeats[selectedMonitor.id] || []) as any}
                  height={240}
                />
              )
            )}
          </div>
        </DialogContent>
      </Dialog>
    </div>
  );
}
