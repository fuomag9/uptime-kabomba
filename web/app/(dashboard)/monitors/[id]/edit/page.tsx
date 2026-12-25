"use client";

import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { apiClient, UpdateMonitorRequest } from '@/lib/api';
import { useParams, useRouter } from 'next/navigation';
import Link from 'next/link';
import MonitorForm from '@/components/monitors/MonitorForm';
import { Card, CardContent } from '@/components/ui/card';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { Skeleton } from '@/components/ui/skeleton';
import { ChevronLeft } from 'lucide-react';
import { toast } from 'sonner';

export default function EditMonitorPage() {
  const params = useParams();
  const router = useRouter();
  const queryClient = useQueryClient();
  const monitorId = parseInt(params.id as string);

  const { data: monitor, isLoading } = useQuery({
    queryKey: ['monitor', monitorId],
    queryFn: () => apiClient.getMonitor(monitorId),
  });

  const updateMutation = useMutation({
    mutationFn: async (data: UpdateMonitorRequest & { notificationIds?: number[], useDefaultNotifications?: boolean }) => {
      const { notificationIds, useDefaultNotifications, ...monitorData } = data;
      await apiClient.updateMonitor(monitorId, monitorData);
      // Update notifications based on user preference
      if (useDefaultNotifications !== undefined) {
        if (useDefaultNotifications) {
          // Use default notifications
          await apiClient.updateMonitorNotifications(monitorId, [], true);
        } else if (notificationIds !== undefined) {
          // Explicit notification configuration
          await apiClient.updateMonitorNotifications(monitorId, notificationIds, false);
        }
      }
    },
    onSuccess: () => {
      toast.success('Monitor updated');
      queryClient.invalidateQueries({ queryKey: ['monitor', monitorId] });
      queryClient.invalidateQueries({ queryKey: ['monitors'] });
      router.push(`/monitors/${monitorId}`);
    },
  });

  if (isLoading) {
    return (
      <div className="max-w-4xl space-y-6">
        <div className="flex items-center gap-2">
          <Skeleton className="h-5 w-5" />
          <Skeleton className="h-8 w-48" />
        </div>
        <Skeleton className="h-4 w-64" />
        <Skeleton className="h-96" />
      </div>
    );
  }

  if (!monitor) {
    return (
      <div className="text-center py-12">
        <p className="text-sm text-gray-600 dark:text-gray-400">Monitor not found</p>
        <Link href="/monitors" className="mt-4 inline-block text-primary hover:underline">
          Back to monitors
        </Link>
      </div>
    );
  }

  return (
    <div className="max-w-4xl">
      <div className="mb-6">
        <div className="flex items-center gap-2 mb-2">
          <Link
            href={`/monitors/${monitorId}`}
            className="text-gray-400 hover:text-gray-600 dark:hover:text-gray-300"
          >
            <ChevronLeft className="h-5 w-5" />
          </Link>
          <h1 className="text-2xl font-semibold text-gray-900 dark:text-white">
            Edit Monitor
          </h1>
        </div>
        <p className="ml-7 text-sm text-gray-700 dark:text-gray-300">
          Update the configuration for {monitor.name}
        </p>
      </div>

      {updateMutation.error && (
        <Alert variant="destructive" className="mb-6">
          <AlertDescription>
            Failed to update monitor: {(updateMutation.error as any).message}
          </AlertDescription>
        </Alert>
      )}

      <Card>
        <CardContent className="p-6">
          <MonitorForm
            initialData={{
              name: monitor.name,
              type: monitor.type,
              url: monitor.url,
              interval: monitor.interval,
              timeout: monitor.timeout,
              resend_interval: monitor.resend_interval,
              ip_version: monitor.ip_version,
              config: monitor.config,
            }}
            monitorId={monitorId}
            notificationsConfigured={monitor.notifications_configured}
            onSubmit={(data) => updateMutation.mutate({
              ...data.monitor,
              active: monitor.active,
              notificationIds: data.notificationIds,
              useDefaultNotifications: data.useDefaultNotifications,
            })}
            onCancel={() => router.push(`/monitors/${monitorId}`)}
            isSubmitting={updateMutation.isPending}
          />
        </CardContent>
      </Card>
    </div>
  );
}
