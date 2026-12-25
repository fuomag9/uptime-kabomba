import { clsx, type ClassValue } from "clsx"
import { twMerge } from "tailwind-merge"

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs))
}

// decodeURIComponent throws on a malformed percent-encoding (e.g. a bare "%"
// from a query param like ?error=%). Query values in this app can come from
// an OAuth provider or another untrusted redirect, so callers must not let
// that throw go unhandled - falls back to the raw string instead.
export function safeDecodeURIComponent(value: string | null): string {
  if (!value) return "";
  try {
    return decodeURIComponent(value);
  } catch {
    return value;
  }
}

// isSafeRedirectPath ensures post-login redirect targets are same-origin relative
// paths and cannot be abused as open redirects (e.g. //evil.com or /\evil.com).
export function isSafeRedirectPath(path: string | null): path is string {
  if (typeof path !== "string") return false;
  return (
    path.startsWith("/") &&
    !path.startsWith("//") &&
    !path.startsWith("/\\") &&
    !/[\r\n]/.test(path)
  );
}
