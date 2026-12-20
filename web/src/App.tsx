import { useEffect, useState } from "react";
import { BrowserRouter, Link, Navigate, Route, Routes } from "react-router-dom";
import { api, ApiError } from "./lib/api";
import type { SetupStatus, User } from "./types";
import { AppShell } from "./components/AppShell";
import { Logo } from "./components/Logo";
import { EmptyState, Spinner } from "./components/ui";
import { LoginPage, SetupPage } from "./pages/AuthPages";
import { ProjectsPage } from "./pages/ProjectsPage";
import { ProjectPage } from "./pages/ProjectPage";
import { ServicesPage } from "./pages/ServicesPage";
import { ImportPage } from "./pages/ImportPage";
import { GitHubPage } from "./pages/GitHubPage";
import { SettingsPage } from "./pages/SettingsPage";
import { SystemPage } from "./pages/SystemPage";
import { TemplatesPage } from "./pages/TemplatesPage";

function BootScreen() {
  return (
    <div className="grid min-h-screen place-items-center bg-zinc-950">
      <div className="flex items-center gap-3">
        <Logo size={28} className="text-zinc-50" />
        <Spinner label="Starting Drydock" />
      </div>
    </div>
  );
}

function NotFoundPage() {
  return (
    <EmptyState
      title="Page not found"
      description="The requested view does not exist."
      action={
        <Link
          to="/"
          className="inline-flex h-9 items-center justify-center rounded-md border border-zinc-800 bg-row px-3 text-[13px] font-medium text-zinc-200 hover:border-zinc-700 hover:bg-zinc-800"
        >
          Back to projects
        </Link>
      }
    />
  );
}

export default function App() {
  const [status, setStatus] = useState<SetupStatus | null>(null);
  const [user, setUser] = useState<User | null>(null);
  const [loading, setLoading] = useState(true);
  const [fatal, setFatal] = useState("");

  useEffect(() => {
    let live = true;
    (async () => {
      try {
        const setup = await api<SetupStatus>("/api/setup/status");
        if (!live) return;
        setStatus(setup);
        if (!setup.needs_setup) {
          try {
            const me = await api<{ user: User }>("/api/auth/me");
            if (live) {
              if (window.location.pathname === "/login" || window.location.pathname === "/setup") {
                window.history.replaceState({}, "", "/projects");
              }
              setUser(me.user);
            }
          } catch (err) {
            if (!(err instanceof ApiError) || err.status !== 401) throw err;
          }
        }
      } catch (err) {
        if (live) setFatal(err instanceof Error ? err.message : "Drydock is not reachable.");
      } finally {
        if (live) setLoading(false);
      }
    })();
    return () => {
      live = false;
    };
  }, []);

  if (loading) return <BootScreen />;
  if (fatal) {
    return (
      <div className="grid min-h-screen place-items-center bg-zinc-950 px-5">
        <div className="max-w-md rounded-lg border border-red-500/20 bg-red-500/10 p-6">
          <h1 className="text-lg font-semibold text-red-300">Drydock is not reachable</h1>
          <p className="mt-2 text-sm text-zinc-300">{fatal}</p>
        </div>
      </div>
    );
  }
  if (status?.needs_setup) {
    return (
      <SetupPage
        onDone={(nextUser) => {
          setUser(nextUser);
          setStatus({ ...status, initialized: true, needs_setup: false });
          window.history.replaceState({}, "", "/projects");
        }}
      />
    );
  }
  if (!user) {
    return (
      <LoginPage
        onDone={(nextUser) => {
          window.history.replaceState({}, "", "/projects");
          setUser(nextUser);
        }}
      />
    );
  }

  return (
    <BrowserRouter>
      <AppShell
        user={user}
        onLogout={() => {
          window.history.replaceState({}, "", "/login");
          setUser(null);
        }}
      >
        <Routes>
          <Route path="/" element={<Navigate to="/projects" replace />} />
          <Route path="/projects" element={<ProjectsPage />} />
          <Route path="/projects/:id" element={<ProjectPage />} />
          <Route path="/templates" element={<TemplatesPage />} />
          <Route path="/services" element={<ServicesPage />} />
          <Route path="/import" element={<ImportPage />} />
          <Route path="/github" element={<GitHubPage />} />
          <Route path="/system" element={<SystemPage user={user} />} />
          <Route
            path="/settings"
            element={
              <SettingsPage
                user={user}
                onLogout={() => {
                  window.history.replaceState({}, "", "/login");
                  setUser(null);
                }}
              />
            }
          />
          <Route path="/login" element={<Navigate to="/" replace />} />
          <Route path="/setup" element={<Navigate to="/" replace />} />
          <Route path="*" element={<NotFoundPage />} />
        </Routes>
      </AppShell>
    </BrowserRouter>
  );
}
