import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { LogOut } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { SystemInfo, User } from "../types";
import { Button, ErrorNote, PageHeader, Panel, Spinner } from "../components/ui";

function accountInitials(user: User) {
  const source = user.name?.trim() || user.email;
  const parts = source.split(/[\s@._-]+/).filter(Boolean);
  return parts.slice(0, 2).map((part) => part.charAt(0).toUpperCase()).join("") || "?";
}

export function SettingsPage({ user, onLogout }: { user: User; onLogout: () => void }) {
  const [info, setInfo] = useState<SystemInfo | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    api<SystemInfo>("/api/system/info")
      .then(setInfo)
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false));
  }, []);

  async function logout() {
    try {
      await api("/api/auth/logout", { method: "POST" });
    } finally {
      onLogout();
    }
  }

  if (loading) return <Spinner label="Loading settings" />;

  return (
    <>
      <PageHeader title="Settings" description="Account and instance details." />
      <div className="space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        <div className="grid items-start gap-4 lg:grid-cols-2">
          <Panel
            title="Account"
            actions={
              <Button variant="neutral" icon={<LogOut className="size-4" aria-hidden="true" />} onClick={logout}>
                Sign out
              </Button>
            }
          >
            <div className="flex items-center gap-3">
              <span className="grid size-10 shrink-0 place-items-center rounded-md border border-zinc-800 bg-zinc-900 text-[13px] font-medium text-zinc-300">
                {accountInitials(user)}
              </span>
              <div className="min-w-0">
                <div className="flex flex-wrap items-center gap-2">
                  <span className="truncate text-sm font-medium text-zinc-100">{user.name || user.email}</span>
                  <span className="rounded border border-zinc-800 bg-zinc-900 px-2 py-0.5 text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                    {user.role}
                  </span>
                </div>
                <div className="mt-1 truncate text-xs text-zinc-500">{user.email}</div>
              </div>
            </div>
          </Panel>

          <Panel title="Instance">
            {info ? (
              <dl className="space-y-3 text-[13px]">
                <div className="flex items-center justify-between gap-3 border-b border-zinc-800 pb-2.5">
                  <dt className="text-zinc-500">Version</dt>
                  <dd className="tabular-nums text-zinc-300">{info.version}</dd>
                </div>
                <div className="flex items-center justify-between gap-3 border-b border-zinc-800 pb-2.5">
                  <dt className="text-zinc-500">Panel domain</dt>
                  <dd className="truncate text-zinc-300">{info.panel_domain || "Not configured"}</dd>
                </div>
                <div className="flex items-center justify-between gap-3 border-b border-zinc-800 pb-2.5">
                  <dt className="text-zinc-500">GitHub App</dt>
                  <dd className="text-zinc-300">{info.github_connected ? "Connected" : "Not connected"}</dd>
                </div>
                <div className="flex items-center justify-between gap-3">
                  <dt className="text-zinc-500">Health endpoint</dt>
                  <dd>
                    <a href="/healthz" target="_blank" rel="noreferrer" className="text-indigo-400 hover:text-indigo-300">
                      /healthz
                    </a>
                  </dd>
                </div>
              </dl>
            ) : null}
            <Link to="/github" className="mt-5 inline-flex text-[13px] font-medium text-indigo-400 hover:text-indigo-300">
              Manage GitHub connection
            </Link>
          </Panel>
        </div>
      </div>
    </>
  );
}
