"use client";

import { Suspense } from 'react';
import AuthorizeContent from './AuthorizeContent';

export default function OAuthAuthorizePage() {
  return (
    <Suspense
      fallback={
        <div className="flex min-h-screen items-center justify-center bg-background">
          <div className="text-center">
            <div className="inline-block h-8 w-8 animate-spin rounded-full border-4 border-solid border-primary border-r-transparent mb-4"></div>
            <p className="text-sm text-muted-foreground">
              Loading authorization request...
            </p>
          </div>
        </div>
      }
    >
      <AuthorizeContent />
    </Suspense>
  );
}
