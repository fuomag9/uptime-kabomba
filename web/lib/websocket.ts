// WebSocket client for real-time updates
import { apiClient } from '@/lib/api';

function getWebSocketURL(): string {
  if (typeof window === 'undefined') return '';

  // If NEXT_PUBLIC_WS_URL is set, use it directly (e.g. for direct backend access)
  const envWsUrl = process.env.NEXT_PUBLIC_WS_URL;
  if (envWsUrl) return envWsUrl;

  // Default: use the same host as the frontend, but with ws/wss protocol
  // Note: Next.js rewrites don't support WebSocket upgrades, so this only works
  // when a reverse proxy (nginx, caddy, etc.) handles the /ws route separately,
  // or when the frontend and backend share the same origin.
  const protocol = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
  const host = window.location.host;
  return `${protocol}//${host}/ws`;
}

export interface WebSocketMessage {
  type: string;
  payload: any;
}

export type MessageHandler = (message: WebSocketMessage) => void;

export class WebSocketClient {
  private ws: WebSocket | null = null;
  private listeners: Map<string, Set<MessageHandler>> = new Map();
  private reconnectTimer?: ReturnType<typeof setTimeout>;
  private reconnectAttempts = 0;
  private maxReconnectAttempts = 5;
  private connected = false;
  private intentionalClose = false;

  // Authentication is via the access_token HttpOnly cookie, which the
  // browser attaches to the WS handshake request automatically - no token
  // needs to be (or can be) passed from JS.
  connect() {
    if (typeof window === 'undefined') return; // Don't connect on server side
    if (
      this.ws &&
      (this.ws.readyState === WebSocket.CONNECTING ||
        this.ws.readyState === WebSocket.OPEN)
    ) {
      return;
    }

    this.intentionalClose = false;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = undefined;
    }

    const url = getWebSocketURL();

    try {
      const socket = new WebSocket(url);
      this.ws = socket;

      socket.onopen = () => {
        console.log('WebSocket connected');
        this.connected = true;
        this.reconnectAttempts = 0;
        this.emit('connected', {});
      };

      socket.onmessage = (event) => {
        try {
          const message: WebSocketMessage = JSON.parse(event.data);
          this.emit(message.type, message.payload);
        } catch (err) {
          console.error('Failed to parse WebSocket message:', err);
        }
      };

      socket.onerror = (error) => {
        console.error('WebSocket error:', error);
        this.emit('error', { error });
      };

      socket.onclose = () => {
        console.log('WebSocket disconnected');
        if (this.ws === socket) {
          this.ws = null;
        }
        this.connected = false;
        this.emit('disconnected', {});
        if (!this.intentionalClose) {
          this.attemptReconnect();
        }
      };
    } catch (err) {
      console.error('Failed to create WebSocket:', err);
      this.attemptReconnect();
    }
  }

  private attemptReconnect() {
    if (this.intentionalClose) return;
    if (this.reconnectAttempts >= this.maxReconnectAttempts) {
      console.error('Max reconnection attempts reached');
      return;
    }

    this.reconnectAttempts++;
    const delay = Math.min(1000 * Math.pow(2, this.reconnectAttempts), 30000);

    console.log(`Reconnecting in ${delay}ms (attempt ${this.reconnectAttempts})`);

    this.reconnectTimer = setTimeout(async () => {
      if (this.intentionalClose) return;
      // Refresh auth cookies before reconnecting so expired 15m access tokens recover.
      await apiClient.refreshSession();
      if (!this.intentionalClose) {
        this.connect();
      }
    }, delay);
  }

  disconnect() {
    this.intentionalClose = true;
    this.reconnectAttempts = 0;
    if (this.reconnectTimer) {
      clearTimeout(this.reconnectTimer);
      this.reconnectTimer = undefined;
    }

    if (this.ws) {
      const socket = this.ws;
      this.ws = null;
      socket.onopen = null;
      socket.onmessage = null;
      socket.onerror = null;
      socket.onclose = null;
      socket.close();
    }

    this.connected = false;
    this.emit('disconnected', {});
  }

  on(event: string, handler: MessageHandler) {
    if (!this.listeners.has(event)) {
      this.listeners.set(event, new Set());
    }
    this.listeners.get(event)!.add(handler);
  }

  off(event: string, handler: MessageHandler) {
    this.listeners.get(event)?.delete(handler);
  }

  private emit(event: string, payload: any) {
    const handlers = this.listeners.get(event);
    if (handlers) {
      handlers.forEach((handler) => {
        try {
          handler({ type: event, payload });
        } catch (err) {
          console.error('Error in WebSocket handler:', err);
        }
      });
    }
  }

  send(type: string, payload: any) {
    if (!this.ws || this.ws.readyState !== WebSocket.OPEN) {
      console.warn('WebSocket not connected, cannot send message');
      return;
    }

    const message: WebSocketMessage = { type, payload };
    this.ws.send(JSON.stringify(message));
  }

  isConnected(): boolean {
    return this.connected && this.ws?.readyState === WebSocket.OPEN;
  }

  // Helper methods for common operations
  subscribe(monitorId: number) {
    this.send('subscribe', { monitorId });
  }

  unsubscribe(monitorId: number) {
    this.send('unsubscribe', { monitorId });
  }

  ping() {
    this.send('ping', {});
  }
}

// Global WebSocket client instance
export const wsClient = new WebSocketClient();
