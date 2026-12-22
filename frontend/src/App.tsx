import React, { Suspense, lazy, useEffect, useState } from 'react';
import { BrowserRouter, NavLink, Route, Routes } from 'react-router-dom';
import { QueryClient, QueryClientProvider, useMutation, useQueryClient } from '@tanstack/react-query';
import {
  LayoutDashboard,
  Upload as UploadIcon,
  TableProperties,
  BarChart3,
  Sparkles,
  CalendarClock,
  FileSpreadsheet,
  Play,
  Leaf,
  LogOut,
} from 'lucide-react';
import { api, AuthUser, setUnauthorizedHandler } from './api/client';

const Login = lazy(() => import('./pages/Login').then((m) => ({ default: m.Login })));
const Dashboard = lazy(() => import('./pages/Dashboard').then((m) => ({ default: m.Dashboard })));
const Upload = lazy(() => import('./pages/Upload').then((m) => ({ default: m.Upload })));
const Ledger = lazy(() => import('./pages/Ledger').then((m) => ({ default: m.Ledger })));
const Analytics = lazy(() => import('./pages/Analytics').then((m) => ({ default: m.Analytics })));
const Insights = lazy(() => import('./pages/Insights').then((m) => ({ default: m.Insights })));
const Recommendations = lazy(() => import('./pages/Recommendations').then((m) => ({ default: m.Recommendations })));
const Reports = lazy(() => import('./pages/Reports').then((m) => ({ default: m.Reports })));

const queryClient = new QueryClient({
  defaultOptions: {
    queries: {
      retry: (failureCount, error) => {
        if ((error as { status?: number })?.status === 401) return false;
        return failureCount < 1;
      },
    },
  },
});

const navItems = [
  { to: '/', label: 'Dashboard', icon: LayoutDashboard },
  { to: '/upload', label: 'Upload & Quality', icon: UploadIcon },
  { to: '/ledger', label: 'Batch Ledger', icon: TableProperties },
  { to: '/analytics', label: 'Analytics', icon: BarChart3 },
  { to: '/insights', label: 'AI Insights', icon: Sparkles },
  { to: '/recommendations', label: 'Recommendations', icon: CalendarClock },
  { to: '/reports', label: 'Reports', icon: FileSpreadsheet },
];

const PageFallback: React.FC = () => (
  <div className="flex h-64 items-center justify-center text-sm text-slate-500">Loading view...</div>
);

interface ShellProps {
  user: AuthUser;
  onLogout: () => void;
}

const Shell: React.FC<ShellProps> = ({ user, onLogout }) => {
  const qc = useQueryClient();
  const runMut = useMutation({
    mutationFn: api.runCalculation,
    onSuccess: () => {
      qc.invalidateQueries();
    },
  });

  const logoutMut = useMutation({
    mutationFn: api.logout,
    onSettled: () => {
      qc.clear();
      onLogout();
    },
  });

  return (
    <div className="flex h-screen overflow-hidden bg-slate-50 print-shell">
      <aside className="no-print flex h-full w-60 shrink-0 flex-col border-r border-slate-200 bg-white">
        <div className="flex items-center gap-2.5 border-b border-slate-200 px-5 py-4">
          <div className="flex h-8 w-8 items-center justify-center rounded-lg bg-emerald-600 text-white">
            <Leaf className="h-5 w-5" />
          </div>
          <div>
            <div className="text-base font-bold tracking-tight text-slate-900">EcoLedger AWS</div>
            <div className="text-[11px] text-slate-500">Batch Carbon Accounting</div>
          </div>
        </div>

        <nav className="flex-1 space-y-1 overflow-y-auto p-3">
          {navItems.map((item) => {
            const Icon = item.icon;
            return (
              <NavLink
                key={item.to}
                to={item.to}
                end={item.to === '/'}
                className={({ isActive }) =>
                  `flex items-center gap-3 rounded-lg px-3 py-2 text-sm font-medium transition ${
                    isActive ? 'bg-emerald-50 text-emerald-700' : 'text-slate-600 hover:bg-slate-100 hover:text-slate-900'
                  }`
                }
              >
                <Icon className="h-4 w-4" />
                {item.label}
              </NavLink>
            );
          })}
        </nav>

        <div className="space-y-3 border-t border-slate-200 p-4">
          <button
            onClick={() => runMut.mutate()}
            disabled={runMut.isPending}
            className="flex w-full items-center justify-center gap-2 rounded-lg bg-emerald-600 px-3 py-2 text-sm font-semibold text-white shadow-sm transition hover:bg-emerald-700 disabled:opacity-60"
          >
            <Play className="h-4 w-4" />
            {runMut.isPending ? 'Calculating...' : 'Run Calculation'}
          </button>
          {runMut.isSuccess && runMut.data.conservation.passed && (
            <div className="text-center text-[11px] text-emerald-700">
              Run #{runMut.data.run_id} complete ({runMut.data.batches_computed} batches)
            </div>
          )}
          {runMut.isSuccess && !runMut.data.conservation.passed && (
            <div className="text-center text-[11px] text-rose-600">
              Run #{runMut.data.run_id} failed conservation (Δ={runMut.data.conservation.max_diff.toExponential(1)}); results were not published
            </div>
          )}
          {runMut.isError && (
            <div className="text-center text-[11px] text-rose-600">
              {(runMut.error as Error).message}
            </div>
          )}

          <div className="flex items-center justify-between gap-2 border-t border-slate-100 pt-3">
            <span className="truncate text-xs text-slate-600" title={user.email}>
              {user.email}
            </span>
            <button
              onClick={() => logoutMut.mutate()}
              disabled={logoutMut.isPending}
              title="Sign out"
              className="inline-flex shrink-0 items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-slate-600 hover:bg-slate-100 hover:text-slate-900"
            >
              <LogOut className="h-3.5 w-3.5" />
              Out
            </button>
          </div>
        </div>
      </aside>

      <main className="flex-1 overflow-y-auto p-6 lg:p-8">
        <Suspense fallback={<PageFallback />}>
          <Routes>
            <Route path="/" element={<Dashboard />} />
            <Route path="/upload" element={<Upload />} />
            <Route path="/ledger" element={<Ledger />} />
            <Route path="/analytics" element={<Analytics />} />
            <Route path="/insights" element={<Insights />} />
            <Route path="/recommendations" element={<Recommendations />} />
            <Route path="/reports" element={<Reports />} />
          </Routes>
        </Suspense>
      </main>
    </div>
  );
};

const AuthGate: React.FC = () => {
  const [user, setUser] = useState<AuthUser | null>(null);
  const [checking, setChecking] = useState(true);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      queryClient.clear();
      setUser(null);
    });
    api
      .me()
      .then((res) => setUser(res.user))
      .catch(() => setUser(null))
      .finally(() => setChecking(false));

    return () => setUnauthorizedHandler(null);
  }, []);

  if (checking) {
    return (
      <div className="flex min-h-screen items-center justify-center bg-slate-50 text-sm text-slate-500">
        Verifying session...
      </div>
    );
  }

  if (!user) {
    return (
      <Suspense fallback={<PageFallback />}>
        <Login onAuthenticated={(res) => setUser(res.user)} />
      </Suspense>
    );
  }

  return (
    <BrowserRouter>
      <Shell user={user} onLogout={() => setUser(null)} />
    </BrowserRouter>
  );
};

export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <AuthGate />
    </QueryClientProvider>
  );
}

export default App;
