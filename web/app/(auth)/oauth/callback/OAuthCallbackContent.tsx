"use client";

import { useEffect, useRef, useState } from 'react';
import { useRouter, useSearchParams } from 'next/navigation';
import { apiClient } from '@/lib/api';
import { isSafeRedirectPath, safeDecodeURIComponent } from '@/lib/utils';

export default function OAuthCallbackContent() {
  const router = useRouter();
  const searchParams = useSearchParams();
  const [error, setError] = useState<string | null>(null);
  const handledRef = useRef(false);

  useEffect(() => {
    // Guard against React StrictMode double-executing the one-time OAuth callback.
    if (handledRef.current) return;
    handledRef.current = true;

    let redirectTimer: ReturnType<typeof setTimeout> | undefined;
    const scheduleLoginRedirect = () => {
      redirectTimer = setTimeout(() => router.push('/login'), 3000);
    };

    const handleCallback = async () => {
      const code = searchParams.get('code');
      const state = searchParams.get('state');
      const errorParam = searchParams.get('error');

      // Handle OAuth provider error
      if (errorParam) {
        setError(safeDecodeURIComponent(errorParam));
        scheduleLoginRedirect();
        return;
      }

      // Validate required parameters
      if (!code || !state) {
        setError('Invalid OAuth callback - missing code or state');
        scheduleLoginRedirect();
        return;
      }

      try {
        // Call backend callback endpoint via apiClient (properly encodes query params).
        // On success the response sets the session as HttpOnly cookies directly.
        const data = await apiClient.oauthCallback(code, state);

        // Handle different response actions
        if (data.action === 'login' || data.action === 'register') {
          let target = '/monitors';
          try {
            const stored = sessionStorage.getItem('post_login_redirect');
            if (stored) {
              sessionStorage.removeItem('post_login_redirect');
              if (isSafeRedirectPath(stored)) {
                target = stored;
              }
            }
          } catch {
            // Ignore storage errors
          }
          router.push(target);
        } else if (data.action === 'link_required') {
          // Pass linking_token via sessionStorage instead of URL query params so it
          // never leaks into browser history, Referer headers, or server access logs.
          try {
            sessionStorage.setItem(
              'oauth_linking',
              JSON.stringify({
                linking_token: data.linking_token || '',
                email: data.email || '',
                message: data.message || 'Account linking required',
              })
            );
          } catch {
            // Ignore storage errors and still navigate
          }
          router.push('/login?action=link_required');
        } else if (data.action === 'error') {
          setError(data.message || 'OAuth authentication failed');
          scheduleLoginRedirect();
        } else {
          throw new Error(`Unknown response action: ${data.action}`);
        }
      } catch (err: any) {
        console.error('OAuth callback error:', err);
        setError(err.message || 'OAuth callback processing failed');
        scheduleLoginRedirect();
      }
    };

    handleCallback();

    return () => {
      if (redirectTimer) {
        clearTimeout(redirectTimer);
      }
    };
  }, [router, searchParams]);

  return (
    <div className="flex min-h-screen items-center justify-center bg-gray-50 dark:bg-gray-900">
      <div className="text-center">
        {error ? (
          <div>
            <div className="text-red-600 dark:text-red-400 text-lg font-semibold mb-2">
              {error}
            </div>
            <div className="text-sm text-gray-600 dark:text-gray-400">
              Redirecting to login...
            </div>
          </div>
        ) : (
          <div>
            <div className="inline-block h-8 w-8 animate-spin rounded-full border-4 border-solid border-primary border-r-transparent mb-4"></div>
            <p className="text-sm text-gray-600 dark:text-gray-400">
              Processing OAuth login...
            </p>
          </div>
        )}
      </div>
    </div>
  );
}
