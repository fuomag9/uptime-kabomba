"use client";

import { useQuery } from '@tanstack/react-query';
import { apiClient, MonitorWithStatus } from '@/lib/api';
import { useMonitorHeartbeat, useMonitorHeartbeats } from '@/hooks/useMonitorHeartbeats';
import Link from 'next/link';
import { usePathname } from 'next/navigation';
import { useEffect, useMemo, useRef, useState } from 'react';
import { Sheet, SheetContent, SheetHeader, SheetTitle } from '@/components/ui/sheet';
import { Input } from '@/components/ui/input';
import { ScrollArea } from '@/components/ui/scroll-area';
import { buttonVariants } from '@/components/ui/button';
import { Skeleton } from '@/components/ui/skeleton';
import { cn } from '@/lib/utils';
import { Plus, Search, Pause } from 'lucide-react';

type SidebarFilter = 'all' | 'down' | 'up' | 'paused';

const STATUS_COLORS = {
  0: { dot: 'bg-red-500', label: 'Down' },
  1: { dot: 'bg-green-500', label: 'Up' },
  2: { dot: 'bg-yellow-500', label: 'Pending' },
  3: { dot: 'bg-blue-500', label: 'Maintenance' },
};

function getSortPriority(monitor: MonitorWithStatus, liveStatus?: number): number {
  if (!monitor.active) return 4;
  const status = liveStatus ?? monitor.last_heartbeat?.status ?? 2;
  if (status === 0) return 0; // Active Down first
  if (status === 2) return 1; // Pending
  if (status === 1) return 2; // Up
  return 3; // Maintenance
}

function MonitorSidebarItem({ monitor }: { monitor: MonitorWithStatus }) {
  const heartbeat = useMonitorHeartbeat(monitor.id);
  const pathname = usePathname();
  const isActive = pathname === `/monitors/${monitor.id}`;

  const status = heartbeat?.status ?? monitor.last_heartbeat?.status ?? 2;
  const ping = heartbeat?.ping ?? monitor.last_heartbeat?.ping;
  const statusStyle = STATUS_COLORS[status as keyof typeof STATUS_COLORS] ?? STATUS_COLORS[2];
  const isDown = monitor.active && status === 0;

  return (
    <Link
      href={`/monitors/${monitor.id}`}
      title={monitor.name}
      className={cn(
        buttonVariants({ variant: "ghost" }),
        "flex w-full min-w-0 justify-start px-3 py-2 h-auto font-normal",
        isActive && "bg-primary text-primary-foreground hover:bg-primary/90 hover:text-primary-foreground",
        !isActive && isDown && "bg-red-500/10 hover:bg-red-500/15",
        !monitor.active && "opacity-65"
      )}
    >
      <div className="flex items-center justify-between w-full min-w-0 gap-2">
        <div className="flex items-center min-w-0 flex-1">
          <span className="relative flex h-2 w-2 mr-2 flex-shrink-0">
            {isDown && (
              <span className="absolute inline-flex h-full w-full animate-ping rounded-full bg-red-500 opacity-75" />
            )}
            <span className={cn("relative inline-flex h-2 w-2 rounded-full", statusStyle.dot)} />
          </span>
          <span className="truncate">{monitor.name}</span>
          {!monitor.active && (
            <Pause
              className={cn(
                "ml-1.5 h-3 w-3 flex-shrink-0",
                isActive ? "text-primary-foreground/80" : "text-muted-foreground"
              )}
              aria-label="Paused"
            />
          )}
        </div>
        {ping !== undefined && monitor.active && (
          <span className={cn(
            "text-xs font-mono tabular-nums flex-shrink-0",
            isActive ? "text-primary-foreground/90" : "text-muted-foreground"
          )}>
            {ping}ms
          </span>
        )}
      </div>
    </Link>
  );
}

function SidebarContent({
  query,
  setQuery,
  filter,
  setFilter,
  counts,
  sortedMonitors,
  totalCount,
  isLoading,
  onClose,
  searchInputRef,
}: {
  query: string;
  setQuery: (q: string) => void;
  filter: SidebarFilter;
  setFilter: (f: SidebarFilter) => void;
  counts: { all: number; down: number; up: number; paused: number };
  sortedMonitors: MonitorWithStatus[];
  totalCount: number;
  isLoading: boolean;
  onClose?: () => void;
  searchInputRef?: React.RefObject<HTMLInputElement | null>;
}) {
  const filterTabs: Array<{ key: SidebarFilter; label: string; count: number; alert?: boolean }> = [
    { key: 'all', label: 'All', count: counts.all },
    { key: 'down', label: 'Down', count: counts.down, alert: counts.down > 0 },
    { key: 'up', label: 'Up', count: counts.up },
    { key: 'paused', label: 'Paused', count: counts.paused },
  ];

  return (
    <div className="flex flex-col h-full min-h-0">
      <div className="p-4 space-y-3">
        <div className="relative">
          <Search className="absolute left-3 top-1/2 -translate-y-1/2 h-4 w-4 text-muted-foreground pointer-events-none" />
          <Input
            ref={searchInputRef}
            id="monitor-search"
            type="search"
            placeholder="Search monitors"
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'Escape') {
                setQuery('');
                event.currentTarget.blur();
              }
            }}
            className="pl-9 pr-11"
          />
          {!query && (
            <kbd className="pointer-events-none absolute right-2.5 top-1/2 -translate-y-1/2 hidden sm:inline-flex items-center rounded border border-border bg-muted px-1.5 py-0.5 text-[10px] font-medium text-muted-foreground">
              ⌘K
            </kbd>
          )}
        </div>

        <div className="grid grid-cols-4 gap-1 rounded-lg bg-muted/60 p-1">
          {filterTabs.map((tab) => (
            <button
              key={tab.key}
              type="button"
              onClick={() => setFilter(tab.key)}
              className={cn(
                "rounded-md px-1 py-1 text-[11px] font-medium transition-colors flex flex-col items-center leading-tight",
                filter === tab.key
                  ? "bg-background text-foreground shadow-sm"
                  : "text-muted-foreground hover:text-foreground"
              )}
            >
              <span>{tab.label}</span>
              <span
                className={cn(
                  "tabular-nums text-[10px] font-semibold mt-0.5",
                  tab.alert && "text-red-600 dark:text-red-400"
                )}
              >
                {tab.count}
              </span>
            </button>
          ))}
        </div>

        <div className="flex items-center justify-between pt-1">
          <h2 className="text-sm font-semibold text-foreground">Monitors</h2>
          <Link
            href="/monitors/new"
            title="Add Monitor"
            onClick={onClose}
            className={cn(
              buttonVariants({ variant: "ghost", size: "icon" }),
              "h-7 w-7"
            )}
          >
            <Plus className="h-4 w-4 text-primary" />
          </Link>
        </div>
      </div>

      <ScrollArea className="flex-1 min-h-0 [&_[data-slot=scroll-area-viewport]>div]:block!">
        <div className="px-4 pb-4">
          {isLoading ? (
            <div className="space-y-2">
              <Skeleton className="h-9 w-full" />
              <Skeleton className="h-9 w-full" />
              <Skeleton className="h-9 w-full" />
            </div>
          ) : sortedMonitors.length > 0 ? (
            <div className="space-y-1">
              {sortedMonitors.map((monitor) => (
                <div key={monitor.id} onClick={onClose}>
                  <MonitorSidebarItem monitor={monitor} />
                </div>
              ))}
            </div>
          ) : totalCount === 0 ? (
            <div className="text-center py-8">
              <p className="text-sm text-muted-foreground">No monitors yet</p>
              <Link
                href="/monitors/new"
                className="mt-2 inline-block text-sm text-primary hover:underline"
                onClick={onClose}
              >
                Add your first monitor
              </Link>
            </div>
          ) : (
            <div className="text-center py-8">
              <p className="text-sm text-muted-foreground">No matching monitors</p>
              <button
                type="button"
                onClick={() => {
                  setQuery('');
                  setFilter('all');
                }}
                className="mt-2 inline-block text-xs text-primary hover:underline"
              >
                Clear filters
              </button>
            </div>
          )}
        </div>
      </ScrollArea>
    </div>
  );
}

export function MonitorSidebar({
  isOpen,
  onClose
}: {
  isOpen?: boolean;
  onClose?: () => void;
}) {
  const { data: monitors = [], isLoading } = useQuery({
    queryKey: ['monitors'],
    queryFn: () => apiClient.getMonitors(),
    refetchInterval: 30000,
  });
  const liveHeartbeats = useMonitorHeartbeats();
  const [query, setQuery] = useState('');
  const [filter, setFilter] = useState<SidebarFilter>('all');
  const pathname = usePathname();
  const desktopSearchRef = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    const handleKeyDown = (e: KeyboardEvent) => {
      const target = e.target as HTMLElement | null;
      const isEditable =
        target &&
        (target.tagName === 'INPUT' ||
          target.tagName === 'TEXTAREA' ||
          target.tagName === 'SELECT' ||
          target.isContentEditable);

      if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') {
        e.preventDefault();
        desktopSearchRef.current?.focus();
      } else if (e.key === '/' && !isEditable && !e.metaKey && !e.ctrlKey && !e.altKey) {
        e.preventDefault();
        desktopSearchRef.current?.focus();
      }
    };

    window.addEventListener('keydown', handleKeyDown);
    return () => window.removeEventListener('keydown', handleKeyDown);
  }, []);

  const counts = useMemo(() => {
    let down = 0;
    let up = 0;
    let paused = 0;
    for (const monitor of monitors) {
      if (!monitor.active) {
        paused++;
        continue;
      }
      const status = liveHeartbeats.get(monitor.id)?.status ?? monitor.last_heartbeat?.status ?? 2;
      if (status === 0) down++;
      else if (status === 1) up++;
    }
    return { all: monitors.length, down, up, paused };
  }, [monitors, liveHeartbeats]);

  const sortedMonitors = useMemo(() => {
    const normalizedQuery = query.trim().toLowerCase();
    const filtered = monitors.filter((monitor) => {
      if (normalizedQuery && !monitor.name.toLowerCase().includes(normalizedQuery)) {
        return false;
      }
      if (filter === 'paused') return !monitor.active;
      if (filter === 'down') {
        const status = liveHeartbeats.get(monitor.id)?.status ?? monitor.last_heartbeat?.status ?? 2;
        return monitor.active && status === 0;
      }
      if (filter === 'up') {
        const status = liveHeartbeats.get(monitor.id)?.status ?? monitor.last_heartbeat?.status ?? 2;
        return monitor.active && status === 1;
      }
      return true;
    });

    return [...filtered].sort((a, b) => {
      const pa = getSortPriority(a, liveHeartbeats.get(a.id)?.status);
      const pb = getSortPriority(b, liveHeartbeats.get(b.id)?.status);
      if (pa !== pb) return pa - pb;
      return a.name.localeCompare(b.name);
    });
  }, [monitors, query, filter, liveHeartbeats]);

  const mobileNavLinks = [
    { href: '/monitors', label: 'Monitors', isActive: pathname === '/monitors' || pathname.startsWith('/monitors/') },
    { href: '/notifications', label: 'Notifications', isActive: pathname === '/notifications' },
    { href: '/certificates', label: 'Certificates', isActive: pathname === '/certificates' },
    { href: '/status-pages', label: 'Status Pages', isActive: pathname === '/status-pages' || pathname.startsWith('/status-pages/') },
    { href: '/settings', label: 'Settings', isActive: pathname === '/settings' },
  ];

  return (
    <>
      {/* Mobile Sheet */}
      <Sheet open={isOpen} onOpenChange={(open) => { if (!open) onClose?.(); }}>
        <SheetContent side="left" className="w-72 p-0 flex flex-col">
          <SheetHeader className="p-4 pb-0">
            <SheetTitle>Monitors</SheetTitle>
          </SheetHeader>
          <div className="flex-1 min-h-0">
            <SidebarContent
              query={query}
              setQuery={setQuery}
              filter={filter}
              setFilter={setFilter}
              counts={counts}
              sortedMonitors={sortedMonitors}
              totalCount={monitors.length}
              isLoading={isLoading}
              onClose={onClose}
            />
          </div>
          <div className="p-4 border-t border-border">
            <div className="space-y-1">
              {mobileNavLinks.map((link) => (
                <Link
                  key={link.href}
                  href={link.href}
                  onClick={onClose}
                  className={cn(
                    buttonVariants({ variant: "ghost" }),
                    "w-full justify-start",
                    link.isActive && "bg-accent text-accent-foreground"
                  )}
                >
                  {link.label}
                </Link>
              ))}
            </div>
          </div>
        </SheetContent>
      </Sheet>

      {/* Desktop Sidebar */}
      <div className="hidden md:flex md:w-64 md:flex-col md:h-full bg-card border-r border-border flex-shrink-0">
        <SidebarContent
          query={query}
          setQuery={setQuery}
          filter={filter}
          setFilter={setFilter}
          counts={counts}
          sortedMonitors={sortedMonitors}
          totalCount={monitors.length}
          isLoading={isLoading}
          onClose={onClose}
          searchInputRef={desktopSearchRef}
        />
      </div>
    </>
  );
}
