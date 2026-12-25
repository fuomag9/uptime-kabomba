"use client";

import { useEffect, useState } from 'react';
import Link from 'next/link';
import { useRouter, useSearchParams } from 'next/navigation';
import { apiClient, ApiError, MCPOAuthAuthorizeInfo } from '@/lib/api';
import { ThemeToggle } from '@/components/ThemeToggle';
import { Button } from '@/components/ui/button';
import { Checkbox } from '@/components/ui/checkbox';
import { Label } from '@/components/ui/label';
import {
  Card,
  CardHeader,
  CardTitle,
  CardDescription,
  CardContent,
  CardFooter,
} from '@/components/ui/card';
import { Alert, AlertDescription } from '@/components/ui/alert';
import { ShieldCheck, AlertCircle, Loader2 } from 'lucide-react';

const SCOPE_DESCRIPTIONS: Record<string, { title: string; description: string }> = {
  'mcp:read': {
    title: 'Read monitoring data (mcp:read)',
    description: 'View monitors, heartbeats, uptime statistics, notifications, status pages, and incidents.',
  },
  'mcp:write': {
    title: 'Manage monitoring data (mcp:write)',
    description: 'Create, update, pause, delete, and test monitors, notifications, status pages, and incidents.',
  },
};

export default function AuthorizeContent() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const [info, setInfo] = useState<MCPOAuthAuthorizeInfo | null>(null);
  const [selectedScopes, setSelectedScopes] = useState<string[]>(['mcp:read']);
  const [loading, setLoading] = useState(true);
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    let active = true;

    const load = async () => {
      try {
        const params = new URLSearchParams(searchParams.toString());
        const data = await apiClient.getMCPOAuthAuthorizeInfo(params);
        if (!active) return;
        setInfo(data);
        const initial = new Set<string>(['mcp:read']);
        if (data.requested_scopes.includes('mcp:write')) {
          initial.add('mcp:write');
        }
        setSelectedScopes(Array.from(initial));
      } catch (err) {
        if (!active) return;
        if (err instanceof ApiError && err.status === 401) {
          const returnTo = `/oauth/authorize${window.location.search}`;
          try {
            sessionStorage.setItem('post_login_redirect', returnTo);
          } catch {
            // Ignore storage errors
          }
          router.replace(`/login?next=${encodeURIComponent(returnTo)}`);
          return;
        }
        let message = 'Invalid authorization request';
        if (err instanceof Error && err.message) {
          try {
            const parsed = JSON.parse(err.message);
            message = parsed.error_description || parsed.error || err.message;
          } catch {
            message = err.message;
          }
        }
        setError(message);
      } finally {
        if (active) setLoading(false);
      }
    };

    load();
    return () => {
      active = false;
    };
  }, [router, searchParams]);

  const toggleScope = (scope: string, checked: boolean) => {
    if (scope === 'mcp:read') return;
    setSelectedScopes((prev) => {
      const next = new Set(prev);
      next.add('mcp:read');
      if (checked) {
        next.add(scope);
      } else {
        next.delete(scope);
      }
      return Array.from(next);
    });
  };

  const handleDecision = async (approve: boolean) => {
    if (!info) return;
    setSubmitting(true);
    setError(null);
    try {
      const res = await apiClient.approveMCPOAuth({
        approve,
        client_id: info.client_id,
        redirect_uri: info.redirect_uri,
        scopes: approve ? selectedScopes : info.requested_scopes,
        resource: info.resource,
        state: info.state,
        code_challenge: info.code_challenge,
        code_challenge_method: info.code_challenge_method,
      });
      window.location.href = res.redirect_url;
    } catch (err) {
      let message = 'Failed to process authorization decision';
      if (err instanceof Error && err.message) {
        try {
          const parsed = JSON.parse(err.message);
          message = parsed.error_description || parsed.error || err.message;
        } catch {
          message = err.message;
        }
      }
      setError(message);
      setSubmitting(false);
    }
  };

  if (loading) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-background">
        <div className="text-center">
          <div className="inline-block h-8 w-8 animate-spin rounded-full border-4 border-solid border-primary border-r-transparent mb-4"></div>
          <p className="text-sm text-muted-foreground">
            Verifying authorization request...
          </p>
        </div>
      </div>
    );
  }

  if (error && !info) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-background px-4 py-12">
        <div className="absolute top-4 right-4">
          <ThemeToggle />
        </div>
        <Card className="w-full max-w-md">
          <CardHeader className="text-center">
            <CardTitle className="text-2xl font-bold">Authorization Error</CardTitle>
            <CardDescription>
              The MCP OAuth request could not be verified.
            </CardDescription>
          </CardHeader>
          <CardContent>
            <Alert variant="destructive">
              <AlertCircle className="h-4 w-4" />
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          </CardContent>
          <CardFooter className="justify-center">
            <Button asChild variant="outline">
              <Link href="/monitors">Back to Monitors</Link>
            </Button>
          </CardFooter>
        </Card>
      </div>
    );
  }

  if (!info) return null;

  return (
    <div className="flex min-h-screen items-center justify-center bg-background px-4 py-12">
      <div className="absolute top-4 right-4">
        <ThemeToggle />
      </div>
      <Card className="w-full max-w-lg">
        <CardHeader className="text-center">
          <div className="mx-auto mb-2 flex h-12 w-12 items-center justify-center rounded-full bg-primary/10 text-primary">
            <ShieldCheck className="h-6 w-6" />
          </div>
          <CardTitle className="text-2xl font-bold">Authorize MCP Client</CardTitle>
          <CardDescription>
            <strong className="text-foreground">{info.client_name}</strong> wants access to your Uptime Kabomba account.
          </CardDescription>
        </CardHeader>

        <CardContent className="space-y-5">
          {error && (
            <Alert variant="destructive">
              <AlertCircle className="h-4 w-4" />
              <AlertDescription>{error}</AlertDescription>
            </Alert>
          )}

          <div className="rounded-md border bg-muted/40 p-3 text-sm space-y-1.5">
            <div>
              <span className="text-muted-foreground">Signed in as: </span>
              <span className="font-medium">
                {info.user.username}
                {info.user.email ? ` (${info.user.email})` : ''}
              </span>
            </div>
            <div className="break-all">
              <span className="text-muted-foreground">Redirect URI: </span>
              <span className="font-mono text-xs">{info.redirect_uri}</span>
            </div>
          </div>

          <div className="space-y-3">
            <Label className="text-sm font-medium">Permissions to grant</Label>
            {info.requested_scopes.map((scope) => {
              const meta = SCOPE_DESCRIPTIONS[scope] || { title: scope, description: '' };
              const isRead = scope === 'mcp:read';
              const checked = isRead || selectedScopes.includes(scope);
              return (
                <div
                  key={scope}
                  className="flex items-start space-x-3 rounded-md border p-3"
                >
                  <Checkbox
                    id={`scope-${scope}`}
                    checked={checked}
                    disabled={isRead || submitting}
                    onCheckedChange={(val) => toggleScope(scope, val === true)}
                    className="mt-0.5"
                  />
                  <div className="space-y-1 leading-none">
                    <Label
                      htmlFor={`scope-${scope}`}
                      className="text-sm font-medium cursor-pointer"
                    >
                      {meta.title}
                      {isRead && (
                        <span className="ml-2 text-xs text-muted-foreground font-normal">
                          (Required)
                        </span>
                      )}
                    </Label>
                    {meta.description && (
                      <p className="text-xs text-muted-foreground">
                        {meta.description}
                      </p>
                    )}
                  </div>
                </div>
              );
            })}
          </div>
        </CardContent>

        <CardFooter className="flex justify-end gap-3">
          <Button
            type="button"
            variant="outline"
            disabled={submitting}
            onClick={() => handleDecision(false)}
          >
            Deny
          </Button>
          <Button
            type="button"
            disabled={submitting}
            onClick={() => handleDecision(true)}
          >
            {submitting ? (
              <>
                <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                Authorizing...
              </>
            ) : (
              'Approve'
            )}
          </Button>
        </CardFooter>
      </Card>
    </div>
  );
}
