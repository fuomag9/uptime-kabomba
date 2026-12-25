// API client for backend communication
// In production (Docker), API requests are proxied through Next.js to backend
// In development, you can set NEXT_PUBLIC_API_URL to http://localhost:8080

const API_BASE_URL = process.env.NEXT_PUBLIC_API_URL || '';

export interface LoginRequest {
  username: string;
  password: string;
}

export interface LoginResponse {
  user: User;
}

export interface User {
  id: number;
  username: string;
  email?: string;
  provider?: string;
  active: boolean;
  created_at: string;
}

export interface OAuthConfig {
  enabled: boolean;
  issuer?: string;
}

export interface OAuthCallbackResponse {
  action: 'login' | 'link_required' | 'register' | 'error';
  user?: User;
  linking_token?: string;
  email?: string;
  message?: string;
}

export interface LinkAccountRequest {
  linking_token: string;
  password: string;
}

export class ApiError extends Error {
  status: number;

  constructor(message: string, status: number) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
  }
}

class ApiClient {
  private baseUrl: string;
  private refreshPromise: Promise<boolean> | null = null;

  constructor(baseUrl: string) {
    this.baseUrl = baseUrl;
  }

  // The access/refresh tokens live in HttpOnly cookies set by the backend -
  // never readable from JS, and sent automatically by the browser via
  // `credentials: 'include'`. There is nothing for the client to store or
  // attach itself; on a 401 (which includes normal access-token expiry,
  // ~15 minutes) we transparently try /api/auth/refresh once and retry the
  // original request rather than forcing a re-login every 15 minutes.
  private async request<T>(
    endpoint: string,
    options: RequestInit = {},
    isRetry = false
  ): Promise<T> {
    const headers: Record<string, string> = {
      'Content-Type': 'application/json',
      ...(options.headers as Record<string, string>),
    };

    const response = await fetch(`${this.baseUrl}${endpoint}`, {
      ...options,
      headers,
      credentials: 'include',
    });

    if (!response.ok) {
      const canRetry =
        response.status === 401 &&
        !isRetry &&
        !endpoint.startsWith('/api/auth/') &&
        !endpoint.startsWith('/api/status/') &&
        endpoint !== '/api/user/change-password';

      if (canRetry && (await this.tryRefresh())) {
        return this.request<T>(endpoint, options, true);
      }

      const errorText = await response.text();
      throw new ApiError(errorText, response.status);
    }

    // Handle empty responses
    const text = await response.text();
    if (!text || text === 'null') {
      return null as T;
    }

    return JSON.parse(text);
  }

  // Single-flight refresh so concurrent 401s share one refresh rotation call
  // instead of racing and revoking the token out from under each other.
  private async tryRefresh(): Promise<boolean> {
    if (this.refreshPromise) {
      return this.refreshPromise;
    }
    this.refreshPromise = (async () => {
      try {
        const response = await fetch(`${this.baseUrl}/api/auth/refresh`, {
          method: 'POST',
          credentials: 'include',
        });
        return response.ok;
      } catch {
        return false;
      } finally {
        this.refreshPromise = null;
      }
    })();
    return this.refreshPromise;
  }

  async refreshSession(): Promise<boolean> {
    return this.tryRefresh();
  }

  // Auth endpoints
  async login(data: LoginRequest): Promise<LoginResponse> {
    return this.request<LoginResponse>('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async setup(data: LoginRequest): Promise<LoginResponse> {
    return this.request<LoginResponse>('/api/auth/setup', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async logout(): Promise<void> {
    await this.request('/api/auth/logout', {
      method: 'POST',
    });
  }

  async getCurrentUser(): Promise<User> {
    return this.request<User>('/api/user/me');
  }

  // OAuth endpoints
  async getOAuthConfig(): Promise<OAuthConfig> {
    return this.request<OAuthConfig>('/api/auth/oauth/config');
  }

  getOAuthAuthorizeUrl(): string {
    return `${this.baseUrl}/api/auth/oauth/authorize`;
  }

  async oauthCallback(code: string, state: string): Promise<OAuthCallbackResponse> {
    const params = new URLSearchParams({ code, state });
    return this.request<OAuthCallbackResponse>(`/api/auth/oauth/callback?${params.toString()}`);
  }

  async linkOAuthAccount(data: LinkAccountRequest): Promise<LoginResponse> {
    return this.request<LoginResponse>('/api/auth/oauth/link', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async getSetupStatus(): Promise<{ setupComplete: boolean }> {
    return this.request<{ setupComplete: boolean }>('/api/auth/status');
  }

  // Monitor endpoints
  async getMonitors(): Promise<MonitorWithStatus[]> {
    const result = await this.request<MonitorWithStatus[] | null>('/api/monitors');
    return result || [];
  }

  async getMonitor(id: number): Promise<Monitor> {
    return this.request<Monitor>(`/api/monitors/${id}`);
  }

  async createMonitor(data: CreateMonitorRequest): Promise<Monitor> {
    return this.request<Monitor>('/api/monitors', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async updateMonitor(id: number, data: UpdateMonitorRequest): Promise<Monitor> {
    return this.request<Monitor>(`/api/monitors/${id}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    });
  }

  async deleteMonitor(id: number): Promise<void> {
    return this.request<void>(`/api/monitors/${id}`, {
      method: 'DELETE',
    });
  }

  async getMonitorNotifications(monitorId: number): Promise<Notification[]> {
    const result = await this.request<Notification[] | null>(
      `/api/monitors/${monitorId}/notifications`
    );
    return result || [];
  }

  async updateMonitorNotifications(
    monitorId: number,
    notificationIds: number[],
    useDefaults?: boolean
  ): Promise<Notification[]> {
    const body: { notification_ids: number[]; use_defaults?: boolean } = {
      notification_ids: notificationIds,
    };
    if (useDefaults !== undefined) {
      body.use_defaults = useDefaults;
    }
    return this.request<Notification[]>(
      `/api/monitors/${monitorId}/notifications`,
      {
        method: 'PUT',
        body: JSON.stringify(body),
      }
    );
  }

  async getMonitorUptime(
    monitorId: number,
    period: '24h' | '7d' | '30d' | '90d' = '24h'
  ): Promise<UptimeStats> {
    return this.request<UptimeStats>(`/api/monitors/${monitorId}/uptime?period=${period}`);
  }

  async getAllMonitorsUptime(
    period: '24h' | '7d' | '30d' | '90d' = '24h'
  ): Promise<Record<number, UptimeStats>> {
    const result = await this.request<Record<number, UptimeStats> | null>(
      `/api/monitors/uptime/all?period=${period}`
    );
    return result || {};
  }

  async getHeartbeats(
    monitorId: number,
    options?: {
      limit?: number;
      period?: '1h' | '3h' | '6h' | '24h';
      startTime?: string;
      endTime?: string;
    }
  ): Promise<Heartbeat[]> {
    const params = new URLSearchParams();
    if (options?.limit) {
      params.append('limit', options.limit.toString());
    }
    if (options?.period) {
      params.append('period', options.period);
    }
    if (options?.startTime) {
      params.append('start_time', options.startTime);
    }
    if (options?.endTime) {
      params.append('end_time', options.endTime);
    }
    const queryString = params.toString();
    const url = `/api/monitors/${monitorId}/heartbeats${queryString ? `?${queryString}` : ''}`;
    const result = await this.request<Heartbeat[] | null>(url);
    return result || [];
  }

  async getUserSettings(): Promise<UserSettings> {
    return this.request<UserSettings>('/api/settings');
  }

  async updateUserSettings(settings: {
    heartbeat_retention_days: number;
    hourly_stat_retention_days: number;
    daily_stat_retention_days: number;
  }): Promise<UserSettings> {
    return this.request<UserSettings>('/api/settings', {
      method: 'PUT',
      body: JSON.stringify(settings),
    });
  }

  async changePassword(currentPassword: string, newPassword: string): Promise<{ message: string }> {
    return this.request<{ message: string }>('/api/user/change-password', {
      method: 'POST',
      body: JSON.stringify({ current_password: currentPassword, new_password: newPassword }),
    });
  }

  // Notification endpoints
  async getNotifications(): Promise<Notification[]> {
    const result = await this.request<Notification[] | null>('/api/notifications');
    return result || [];
  }

  async getNotification(id: number): Promise<Notification> {
    return this.request<Notification>(`/api/notifications/${id}`);
  }

  async createNotification(data: CreateNotificationRequest): Promise<Notification> {
    return this.request<Notification>('/api/notifications', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async updateNotification(id: number, data: UpdateNotificationRequest): Promise<Notification> {
    return this.request<Notification>(`/api/notifications/${id}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    });
  }

  async deleteNotification(id: number): Promise<void> {
    return this.request<void>(`/api/notifications/${id}`, {
      method: 'DELETE',
    });
  }

  async testNotification(id: number): Promise<{ message: string }> {
    return this.request<{ message: string }>(`/api/notifications/${id}/test`, {
      method: 'POST',
    });
  }

  async getNotificationProviders(): Promise<NotificationProvider[]> {
    const result = await this.request<NotificationProvider[] | null>('/api/notifications/providers');
    return result || [];
  }

  // Status Page endpoints
  async getStatusPages(): Promise<StatusPage[]> {
    const result = await this.request<StatusPage[] | null>('/api/status-pages');
    return result || [];
  }

  async getStatusPage(id: number): Promise<StatusPageWithMonitors> {
    return this.request<StatusPageWithMonitors>(`/api/status-pages/${id}`);
  }

  async createStatusPage(data: CreateStatusPageRequest): Promise<StatusPage> {
    return this.request<StatusPage>('/api/status-pages', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async updateStatusPage(id: number, data: UpdateStatusPageRequest): Promise<StatusPage> {
    return this.request<StatusPage>(`/api/status-pages/${id}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    });
  }

  async deleteStatusPage(id: number): Promise<void> {
    return this.request<void>(`/api/status-pages/${id}`, {
      method: 'DELETE',
    });
  }

  async getPublicStatusPage(slug: string, password?: string): Promise<PublicStatusPage> {
    const headers: Record<string, string> = {};
    if (password) {
      headers['X-Status-Page-Password'] = password;
    }
    return this.request<PublicStatusPage>(`/api/status/${slug}`, { headers });
  }

  async getPublicStatusPageHeartbeats(
    slug: string,
    monitorId: number,
    options?: { limit?: number; period?: '1h' },
    password?: string
  ): Promise<Heartbeat[]> {
    const params = new URLSearchParams();
    if (options?.limit) {
      params.append('limit', options.limit.toString());
    }
    if (options?.period) {
      params.append('period', options.period);
    }
    const headers: Record<string, string> = {};
    if (password) {
      headers['X-Status-Page-Password'] = password;
    }
    const queryString = params.toString();
    const url = `/api/status/${slug}/monitors/${monitorId}/heartbeats${queryString ? `?${queryString}` : ''}`;
    const result = await this.request<Heartbeat[] | null>(url, { headers });
    return result || [];
  }

  async getIncidents(statusPageId: number): Promise<Incident[]> {
    const result = await this.request<Incident[] | null>(`/api/status-pages/${statusPageId}/incidents`);
    return result || [];
  }

  async createIncident(statusPageId: number, data: CreateIncidentRequest): Promise<Incident> {
    return this.request<Incident>(`/api/status-pages/${statusPageId}/incidents`, {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async deleteIncident(statusPageId: number, incidentId: number): Promise<void> {
    return this.request<void>(`/api/status-pages/${statusPageId}/incidents/${incidentId}`, {
      method: 'DELETE',
    });
  }

  // Certificate endpoints
  async getCertificates(): Promise<Certificate[]> {
    const result = await this.request<Certificate[] | null>('/api/certificates');
    return result || [];
  }

  async getCertificate(id: number): Promise<Certificate> {
    return this.request<Certificate>(`/api/certificates/${id}`);
  }

  async createCertificate(data: CreateCertificateRequest): Promise<Certificate> {
    return this.request<Certificate>('/api/certificates', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async updateCertificate(id: number, data: UpdateCertificateRequest): Promise<Certificate> {
    return this.request<Certificate>(`/api/certificates/${id}`, {
      method: 'PUT',
      body: JSON.stringify(data),
    });
  }

  async deleteCertificate(id: number): Promise<void> {
    return this.request<void>(`/api/certificates/${id}`, {
      method: 'DELETE',
    });
  }

  // Page Change Snapshots
  async getMonitorSnapshots(monitorId: number, limit?: number): Promise<PageChangeSnapshot[]> {
    const params = limit ? `?limit=${limit}` : '';
    return this.request<PageChangeSnapshot[]>(`/api/monitors/${monitorId}/snapshots${params}`);
  }

  getScreenshotUrl(monitorId: number, snapshotId: number, type: 'screenshot' | 'diff' | 'baseline'): string {
    return `${this.baseUrl}/api/monitors/${monitorId}/snapshots/${snapshotId}/${type}`;
  }

  // MCP OAuth 2.1 endpoints
  async getMCPOAuthAuthorizeInfo(params: URLSearchParams): Promise<MCPOAuthAuthorizeInfo> {
    return this.request<MCPOAuthAuthorizeInfo>(`/api/mcp/oauth/authorize-info?${params.toString()}`);
  }

  async approveMCPOAuth(data: MCPOAuthApproveRequest): Promise<MCPOAuthApproveResponse> {
    return this.request<MCPOAuthApproveResponse>('/api/mcp/oauth/approve', {
      method: 'POST',
      body: JSON.stringify(data),
    });
  }

  async getMCPOAuthGrants(): Promise<MCPOAuthGrant[]> {
    const result = await this.request<MCPOAuthGrant[] | null>('/api/mcp/oauth/grants');
    return result || [];
  }

  async revokeMCPOAuthGrant(clientId: string): Promise<void> {
    return this.request<void>(`/api/mcp/oauth/grants/${encodeURIComponent(clientId)}`, {
      method: 'DELETE',
    });
  }
}

// Monitor types
export interface Monitor {
  id: number;
  user_id: number;
  name: string;
  type: string;
  url: string;
  interval: number;
  timeout: number;
  resend_interval: number;
  ip_version: string;
  active: boolean;
  notifications_configured: boolean; // true if using explicit config, false if using defaults
  config: Record<string, any>;
  created_at: string;
  updated_at: string;
}

export interface CreateMonitorRequest {
  name: string;
  type: string;
  url: string;
  interval?: number;
  timeout?: number;
  resend_interval?: number;
  ip_version?: string;
  config?: Record<string, any>;
}

export interface UpdateMonitorRequest extends CreateMonitorRequest {
  active?: boolean;
}

export interface Certificate {
  id: number;
  user_id: number;
  name: string;
  cert_pem: string;
  ca_pem: string;
  created_at: string;
  updated_at: string;
  // key_pem is intentionally absent — never returned by the API
}

export interface CreateCertificateRequest {
  name: string;
  cert_pem: string;
  key_pem: string;
  ca_pem?: string;
}

export interface UpdateCertificateRequest {
  name: string;
  cert_pem: string;
  key_pem?: string; // omit to keep existing key
  ca_pem?: string;
}

export interface MonitorNotificationLink {
  notification_ids: number[];
}

export interface PageChangeSnapshot {
  id: number;
  monitor_id: number;
  heartbeat_id: number | null;
  screenshot_path: string;
  baseline_path: string;
  diff_path: string;
  html_hash: string;
  runtime_metrics: string;
  change_score: number;
  image_score: number;
  html_score: number;
  runtime_score: number;
  is_baseline: boolean;
  created_at: string;
}

export interface UptimeStats {
  monitor_id: number;
  uptime_percentage: number;
  total_checks: number;
  up_checks: number;
  down_checks: number;
  average_ping: number;
  start_time: string;
  end_time: string;
}

export interface Heartbeat {
  id: number;
  monitor_id: number;
  status: number; // 0=down, 1=up, 2=pending, 3=maintenance
  ping: number;
  important: boolean;
  message: string;
  time: string;
}

export interface UserSettings {
  id: number;
  user_id: number;
  heartbeat_retention_days: number;
  hourly_stat_retention_days: number;
  daily_stat_retention_days: number;
  created_at: string;
  updated_at: string;
}

// Notification types
export interface Notification {
  id: number;
  user_id: number;
  name: string;
  type: string;
  config: string; // JSON string from backend
  is_default: boolean;
  active: boolean;
  created_at: string;
  updated_at: string;
}

export interface CreateNotificationRequest {
  name: string;
  type: string;
  config: Record<string, any>;
  is_default?: boolean;
  active?: boolean;
}

export interface UpdateNotificationRequest extends CreateNotificationRequest {}

export interface NotificationProvider {
  name: string;
  label: string;
}

// Status Page types
export interface StatusPage {
  id: number;
  user_id: number;
  slug: string;
  title: string;
  description: string;
  published: boolean;
  show_powered_by: boolean;
  theme: string;
  custom_css: string;
  created_at: string;
  updated_at: string;
}

export interface StatusPageWithMonitors {
  id: number;
  user_id: number;
  slug: string;
  title: string;
  description: string;
  published: boolean;
  show_powered_by: boolean;
  theme: string;
  custom_css: string;
  created_at: string;
  updated_at: string;
  monitors: Monitor[];
}

export interface CreateStatusPageRequest {
  slug: string;
  title: string;
  description?: string;
  published?: boolean;
  show_powered_by?: boolean;
  theme?: string;
  custom_css?: string;
  password?: string;
  monitor_ids?: number[];
}

export interface UpdateStatusPageRequest extends CreateStatusPageRequest {}

export interface Incident {
  id: number;
  status_page_id: number;
  title: string;
  content: string;
  style: string; // info, warning, danger, success
  pin: boolean;
  created_at: string;
  updated_at: string;
}

export interface CreateIncidentRequest {
  title: string;
  content: string;
  style?: string;
  pin?: boolean;
}

export interface MonitorWithStatus extends Monitor {
  last_heartbeat?: Heartbeat;
  history?: StatusHistoryBucket[];
}

export interface StatusHistoryBucket {
  start: string;
  status: number;
}

export interface PublicStatusPage {
  page: StatusPage;
  monitors: MonitorWithStatus[];
  incidents: Incident[];
}

export interface MCPOAuthAuthorizeInfo {
  client_id: string;
  client_name: string;
  redirect_uri: string;
  requested_scopes: string[];
  available_scopes: string[];
  resource: string;
  state: string;
  code_challenge: string;
  code_challenge_method: string;
  user: {
    id: number;
    username: string;
    email?: string;
  };
}

export interface MCPOAuthApproveRequest {
  approve: boolean;
  client_id: string;
  redirect_uri: string;
  scopes: string[];
  resource: string;
  state: string;
  code_challenge: string;
  code_challenge_method: string;
}

export interface MCPOAuthApproveResponse {
  redirect_url: string;
}

export interface MCPOAuthGrant {
  client_id: string;
  client_name: string;
  scopes: string[];
  created_at: string;
  last_used_at?: string;
}

export const apiClient = new ApiClient(API_BASE_URL);
