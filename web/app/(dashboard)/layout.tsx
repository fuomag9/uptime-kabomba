"use client";

import { useEffect, useState } from 'react';
import { useRouter, usePathname } from 'next/navigation';
import { useQueryClient } from '@tanstack/react-query';
import { apiClient, User } from '@/lib/api';
import { wsClient } from '@/lib/websocket';
import { useWebSocket } from '@/hooks/useWebSocket';
import { clearHeartbeatState } from '@/hooks/useMonitorHeartbeats';
import { ThemeToggle } from '@/components/ThemeToggle';
import { MonitorSidebar } from '@/components/MonitorSidebar';
import Link from 'next/link';
import { Button } from '@/components/ui/button';
import { cn } from '@/lib/utils';
import { Menu, LogOut } from 'lucide-react';

export default function DashboardLayout({
  children,
}: {
  children: React.ReactNode;
}) {
  const router = useRouter();
  const pathname = usePathname();
  const queryClient = useQueryClient();
  const [user, setUser] = useState<User | null>(null);
  const { connected } = useWebSocket(user !== null);

  const [sidebarOpen, setSidebarOpen] = useState(false);

  useEffect(() => {
    // Auth is via an HttpOnly session cookie, so getCurrentUser() (which
    // relies on it, and transparently refreshes an expired access token
    // once via apiClient's 401 handling) is the only way to know whether
    // the user is actually logged in.
    apiClient.getCurrentUser()
      .then(setUser)
      .catch(() => router.push('/login'));
  }, [router]);

  const handleLogout = async () => {
    try {
      await apiClient.logout();
    } catch (err) {
      console.error('Logout failed:', err);
    } finally {
      wsClient.disconnect();
      clearHeartbeatState();
      queryClient.clear();
      setUser(null);
      router.push('/login');
    }
  };

  if (!user) {
    return (
      <div className="flex h-screen items-center justify-center bg-background">
        <div className="h-8 w-8 animate-spin rounded-full border-4 border-solid border-primary border-r-transparent" />
      </div>
    );
  }

  const navLinks = [
    { href: '/notifications', label: 'Notifications', isActive: pathname === '/notifications' },
    { href: '/certificates', label: 'Certificates', isActive: pathname === '/certificates' },
    { href: '/status-pages', label: 'Status Pages', isActive: pathname === '/status-pages' || pathname.startsWith('/status-pages/') },
    { href: '/settings', label: 'Settings', isActive: pathname === '/settings' },
  ];

  return (
    <div className="flex h-screen flex-col bg-background">
      <header className="bg-card shadow z-10 flex-shrink-0">
        <div className="px-4 sm:px-6 lg:px-8">
          <div className="flex h-16 justify-between items-center">
            <div className="flex items-center">
              <Button
                variant="ghost"
                size="icon"
                className="md:hidden -ml-2 mr-2"
                onClick={() => setSidebarOpen(true)}
              >
                <Menu className="h-6 w-6" />
                <span className="sr-only">Open sidebar</span>
              </Button>
              <h1 className="text-xl font-bold text-foreground">
                Uptime Kabomba
              </h1>
              {connected && (
                <div className="ml-4 items-center hidden sm:flex" title="Real-time updates active">
                  <div className="h-2 w-2 rounded-full bg-green-500" />
                </div>
              )}
            </div>
            <div className="flex items-center space-x-4">
              <nav className="hidden md:flex items-center space-x-4">
                {navLinks.map((link) => (
                  <Link
                    key={link.href}
                    href={link.href}
                    className={cn(
                      "text-sm font-medium transition-colors",
                      link.isActive
                        ? "text-primary"
                        : "text-muted-foreground hover:text-foreground"
                    )}
                  >
                    {link.label}
                  </Link>
                ))}
              </nav>
              <ThemeToggle />
              <div className="hidden md:flex items-center space-x-4">
                <span className="text-sm text-muted-foreground">
                  {user?.username}
                </span>
                <Button variant="secondary" size="sm" onClick={handleLogout}>
                  <LogOut className="h-4 w-4 mr-2" />
                  Logout
                </Button>
              </div>
              <Button
                variant="ghost"
                size="icon"
                className="md:hidden"
                onClick={handleLogout}
                title="Logout"
              >
                <LogOut className="h-5 w-5" />
              </Button>
            </div>
          </div>
        </div>
      </header>

      <div className="flex flex-1 overflow-hidden">
        <MonitorSidebar isOpen={sidebarOpen} onClose={() => setSidebarOpen(false)} />

        <main className="flex-1 overflow-y-auto w-full">
          <div className="px-4 sm:px-6 lg:px-8 py-8">
            {children}
          </div>
        </main>
      </div>
    </div>
  );
}
