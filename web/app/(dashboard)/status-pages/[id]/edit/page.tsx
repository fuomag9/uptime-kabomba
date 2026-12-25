'use client';

import { useState, useEffect } from 'react';
import { useRouter, useParams } from 'next/navigation';
import Link from 'next/link';
import { apiClient, Incident, Monitor } from '@/lib/api';
import { Card, CardContent, CardHeader, CardTitle, CardDescription } from '@/components/ui/card';
import { Input } from '@/components/ui/input';
import { Label } from '@/components/ui/label';
import { Textarea } from '@/components/ui/textarea';
import { Checkbox } from '@/components/ui/checkbox';
import { Badge } from '@/components/ui/badge';
import { Button } from '@/components/ui/button';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Separator } from '@/components/ui/separator';
import { Skeleton } from '@/components/ui/skeleton';
import { ChevronLeft, Pin, Trash2 } from 'lucide-react';
import { toast } from 'sonner';

const INCIDENT_STYLE_BADGES: Record<string, string> = {
  info: 'bg-blue-100 text-blue-800 dark:bg-blue-900/30 dark:text-blue-300',
  warning: 'bg-yellow-100 text-yellow-800 dark:bg-yellow-900/30 dark:text-yellow-300',
  danger: 'bg-red-100 text-red-800 dark:bg-red-900/30 dark:text-red-300',
  success: 'bg-green-100 text-green-800 dark:bg-green-900/30 dark:text-green-300',
};

export default function EditStatusPagePage() {
  const router = useRouter();
  const params = useParams();
  const pageId = parseInt(params.id as string);

  const [monitors, setMonitors] = useState<Monitor[]>([]);
  const [slug, setSlug] = useState('');
  const [title, setTitle] = useState('');
  const [description, setDescription] = useState('');
  const [published, setPublished] = useState(false);
  const [showPoweredBy, setShowPoweredBy] = useState(true);
  const [theme, setTheme] = useState('light');
  const [customCss, setCustomCss] = useState('');
  const [password, setPassword] = useState('');
  const [selectedMonitorIds, setSelectedMonitorIds] = useState<number[]>([]);
  const [loading, setLoading] = useState(true);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Incidents state
  const [incidents, setIncidents] = useState<Incident[]>([]);
  const [incidentTitle, setIncidentTitle] = useState('');
  const [incidentContent, setIncidentContent] = useState('');
  const [incidentStyle, setIncidentStyle] = useState('info');
  const [incidentPin, setIncidentPin] = useState(false);
  const [postingIncident, setPostingIncident] = useState(false);

  useEffect(() => {
    loadData();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [pageId]);

  async function loadData() {
    try {
      setLoading(true);
      const [statusPageData, monitorList, incidentList] = await Promise.all([
        apiClient.getStatusPage(pageId),
        apiClient.getMonitors(),
        apiClient.getIncidents(pageId).catch(() => [] as Incident[]),
      ]);

      setSlug(statusPageData.slug);
      setTitle(statusPageData.title);
      setDescription(statusPageData.description || '');
      setPublished(statusPageData.published);
      setShowPoweredBy(statusPageData.show_powered_by);
      setTheme(statusPageData.theme || 'light');
      setCustomCss(statusPageData.custom_css || '');
      setSelectedMonitorIds(statusPageData.monitors?.map(m => m.id) || []);

      setMonitors(monitorList);
      setIncidents(incidentList);
    } catch (err: any) {
      console.error('Failed to load status page:', err);
      setError(err.message || 'Failed to load status page');
      if (err.status === 404) {
        router.push('/status-pages');
      }
    } finally {
      setLoading(false);
    }
  }

  function toggleMonitor(monitorId: number) {
    if (selectedMonitorIds.includes(monitorId)) {
      setSelectedMonitorIds(selectedMonitorIds.filter((id) => id !== monitorId));
    } else {
      setSelectedMonitorIds([...selectedMonitorIds, monitorId]);
    }
  }

  async function handleSubmit(e: React.FormEvent) {
    e.preventDefault();
    setSaving(true);
    setError(null);

    try {
      const data = {
        slug,
        title,
        description,
        published,
        show_powered_by: showPoweredBy,
        theme,
        custom_css: customCss,
        password: password || undefined,
        monitor_ids: selectedMonitorIds,
      };

      await apiClient.updateStatusPage(pageId, data);
      toast.success('Status page saved');
      router.push('/status-pages');
    } catch (err: any) {
      console.error('Failed to update status page:', err);
      setError(err.message || 'Failed to update status page');
    } finally {
      setSaving(false);
    }
  }

  async function handleCreateIncident(e: React.FormEvent) {
    e.preventDefault();
    if (!incidentTitle.trim() || !incidentContent.trim()) return;
    setPostingIncident(true);
    try {
      const created = await apiClient.createIncident(pageId, {
        title: incidentTitle.trim(),
        content: incidentContent.trim(),
        style: incidentStyle,
        pin: incidentPin,
      });
      setIncidents((prev) =>
        [created, ...prev].sort((a, b) => Number(b.pin) - Number(a.pin))
      );
      setIncidentTitle('');
      setIncidentContent('');
      setIncidentStyle('info');
      setIncidentPin(false);
      toast.success('Incident posted');
    } catch (err: any) {
      toast.error(err?.message || 'Failed to post incident');
    } finally {
      setPostingIncident(false);
    }
  }

  async function handleDeleteIncident(incidentId: number) {
    try {
      await apiClient.deleteIncident(pageId, incidentId);
      setIncidents((prev) => prev.filter((inc) => inc.id !== incidentId));
      toast.success('Incident deleted');
    } catch (err: any) {
      toast.error(err?.message || 'Failed to delete incident');
    }
  }

  if (loading) {
    return (
      <div className="max-w-4xl mx-auto space-y-6">
        <div>
          <Skeleton className="h-8 w-48" />
          <Skeleton className="mt-2 h-4 w-72" />
        </div>
        <Skeleton className="h-[600px] w-full" />
      </div>
    );
  }

  return (
    <div className="max-w-4xl mx-auto space-y-6">
      <div>
        <div className="flex items-center gap-2">
          <Link
            href="/status-pages"
            className="text-muted-foreground hover:text-foreground transition-colors"
            aria-label="Back to status pages"
          >
            <ChevronLeft className="h-5 w-5" />
          </Link>
          <h1 className="text-2xl font-bold">Edit Status Page</h1>
        </div>
        <p className="mt-1 ml-7 text-sm text-muted-foreground">
          Update your public status page settings and post incidents
        </p>
      </div>

      <Card>
        <CardContent className="pt-6">
          <form onSubmit={handleSubmit} className="space-y-6">
            {error && (
              <Alert variant="destructive">
                <AlertDescription>{error}</AlertDescription>
              </Alert>
            )}

            <div className="space-y-2">
              <Label htmlFor="title">Title *</Label>
              <Input
                id="title"
                type="text"
                value={title}
                onChange={(e) => setTitle(e.target.value)}
                required
              />
            </div>

            <div className="space-y-2">
              <Label htmlFor="slug">Slug *</Label>
              <div className="flex items-center">
                <span className="text-sm text-muted-foreground mr-2">/status/</span>
                <Input
                  id="slug"
                  type="text"
                  value={slug}
                  onChange={(e) => setSlug(e.target.value)}
                  pattern="[a-z0-9-]+"
                  className="flex-1 font-mono"
                  required
                />
              </div>
              <p className="text-xs text-muted-foreground">
                Lowercase letters, numbers, and hyphens only
              </p>
            </div>

            <div className="space-y-2">
              <Label htmlFor="description">Description</Label>
              <Textarea
                id="description"
                value={description}
                onChange={(e) => setDescription(e.target.value)}
                rows={3}
              />
            </div>

            <Separator />

            <div className="space-y-2">
              <Label>Monitors</Label>
              <div className="border border-input rounded-lg p-4 max-h-60 overflow-y-auto space-y-2">
                {monitors.length === 0 ? (
                  <p className="text-sm text-muted-foreground">No monitors available</p>
                ) : (
                  monitors.map((monitor) => (
                    <div key={monitor.id} className="flex items-center gap-2">
                      <Checkbox
                        id={`monitor-${monitor.id}`}
                        checked={selectedMonitorIds.includes(monitor.id)}
                        onCheckedChange={() => toggleMonitor(monitor.id)}
                      />
                      <Label htmlFor={`monitor-${monitor.id}`} className="cursor-pointer font-normal">
                        {monitor.name}
                        <span className="ml-2 text-xs text-muted-foreground">({monitor.type})</span>
                      </Label>
                    </div>
                  ))
                )}
              </div>
            </div>

            <Separator />

            <div className="space-y-2">
              <Label htmlFor="theme">Theme</Label>
              <select
                id="theme"
                value={theme}
                onChange={(e) => setTheme(e.target.value)}
                className="flex h-8 w-full rounded-lg border border-input bg-transparent px-2.5 py-1 text-base transition-colors outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 md:text-sm dark:bg-input/30"
              >
                <option value="light">Light</option>
                <option value="dark">Dark</option>
              </select>
            </div>

            <div className="space-y-2">
              <Label htmlFor="password">Password Protection (optional)</Label>
              <Input
                id="password"
                type="password"
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder="Leave empty to keep current password or no password"
              />
              <p className="text-xs text-muted-foreground">
                Set a password to restrict access to this status page
              </p>
            </div>

            <div className="space-y-2">
              <Label htmlFor="custom-css">Custom CSS (optional)</Label>
              <Textarea
                id="custom-css"
                value={customCss}
                onChange={(e) => setCustomCss(e.target.value)}
                rows={6}
                className="font-mono text-sm"
                placeholder=".custom-header { color: #333; }"
              />
            </div>

            <Separator />

            <div className="space-y-3">
              <div className="flex items-center gap-2">
                <Checkbox
                  id="status-page-published"
                  checked={published}
                  onCheckedChange={(checked) => setPublished(checked as boolean)}
                />
                <Label htmlFor="status-page-published" className="cursor-pointer font-normal">
                  Publish status page
                </Label>
              </div>

              <div className="flex items-center gap-2">
                <Checkbox
                  id="status-page-powered-by"
                  checked={showPoweredBy}
                  onCheckedChange={(checked) => setShowPoweredBy(checked as boolean)}
                />
                <Label htmlFor="status-page-powered-by" className="cursor-pointer font-normal">
                  Show &quot;Powered by Uptime Kabomba&quot; footer
                </Label>
              </div>
            </div>

            <Separator />

            <div className="flex justify-end gap-3">
              <Button
                type="button"
                variant="outline"
                onClick={() => router.push('/status-pages')}
                disabled={saving}
              >
                Cancel
              </Button>
              <Button type="submit" disabled={saving}>
                {saving ? 'Saving...' : 'Save Changes'}
              </Button>
            </div>
          </form>
        </CardContent>
      </Card>

      {/* Incidents Management */}
      <Card>
        <CardHeader>
          <CardTitle>Incidents &amp; Announcements</CardTitle>
          <CardDescription>
            Post maintenance notices or outage updates displayed at the top of your public status page.
          </CardDescription>
        </CardHeader>
        <CardContent className="space-y-6">
          <form onSubmit={handleCreateIncident} className="space-y-4 rounded-lg border border-border p-4 bg-muted/20">
            <div className="grid grid-cols-1 sm:grid-cols-3 gap-4">
              <div className="sm:col-span-2 space-y-2">
                <Label htmlFor="incident-title">Title</Label>
                <Input
                  id="incident-title"
                  placeholder="Scheduled database maintenance"
                  value={incidentTitle}
                  onChange={(e) => setIncidentTitle(e.target.value)}
                  required
                />
              </div>
              <div className="space-y-2">
                <Label htmlFor="incident-style">Severity</Label>
                <select
                  id="incident-style"
                  value={incidentStyle}
                  onChange={(e) => setIncidentStyle(e.target.value)}
                  className="flex h-9 w-full rounded-lg border border-input bg-background px-2.5 py-1 text-sm outline-none focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50"
                >
                  <option value="info">Info</option>
                  <option value="warning">Warning</option>
                  <option value="danger">Danger</option>
                  <option value="success">Resolved / Success</option>
                </select>
              </div>
            </div>

            <div className="space-y-2">
              <Label htmlFor="incident-content">Message</Label>
              <Textarea
                id="incident-content"
                rows={3}
                placeholder="Share details, expected duration, or mitigation steps..."
                value={incidentContent}
                onChange={(e) => setIncidentContent(e.target.value)}
                required
              />
            </div>

            <div className="flex flex-wrap items-center justify-between gap-3">
              <div className="flex items-center gap-2">
                <Checkbox
                  id="incident-pin"
                  checked={incidentPin}
                  onCheckedChange={(checked) => setIncidentPin(checked as boolean)}
                />
                <Label htmlFor="incident-pin" className="cursor-pointer font-normal text-sm">
                  Pin to top
                </Label>
              </div>
              <Button type="submit" size="sm" disabled={postingIncident}>
                {postingIncident ? 'Posting...' : 'Post Incident'}
              </Button>
            </div>
          </form>

          {incidents.length === 0 ? (
            <p className="text-sm text-muted-foreground text-center py-4">
              No incidents posted yet.
            </p>
          ) : (
            <div className="space-y-3">
              {incidents.map((incident) => (
                <div
                  key={incident.id}
                  className="rounded-lg border border-border p-4 flex items-start justify-between gap-4"
                >
                  <div className="space-y-1 min-w-0 flex-1">
                    <div className="flex flex-wrap items-center gap-2">
                      <span className="font-semibold text-sm text-foreground">
                        {incident.title}
                      </span>
                      <Badge className={INCIDENT_STYLE_BADGES[incident.style] || INCIDENT_STYLE_BADGES.info}>
                        {incident.style}
                      </Badge>
                      {incident.pin && (
                        <Badge variant="outline" className="gap-1 text-xs">
                          <Pin className="h-3 w-3" />
                          Pinned
                        </Badge>
                      )}
                    </div>
                    <p className="text-sm text-muted-foreground whitespace-pre-wrap">
                      {incident.content}
                    </p>
                    <p className="text-xs text-muted-foreground">
                      {new Date(incident.created_at).toLocaleString()}
                    </p>
                  </div>
                  <Button
                    variant="ghost"
                    size="icon"
                    className="text-muted-foreground hover:text-destructive flex-shrink-0"
                    onClick={() => handleDeleteIncident(incident.id)}
                    title="Delete incident"
                  >
                    <Trash2 className="h-4 w-4" />
                  </Button>
                </div>
              ))}
            </div>
          )}
        </CardContent>
      </Card>
    </div>
  );
}
