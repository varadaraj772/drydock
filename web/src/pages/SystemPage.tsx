import { useEffect, useRef, useState } from "react";
import { Database, Download, RefreshCw, Upload } from "lucide-react";
import { api, download, errorMessage } from "../lib/api";
import type { SystemInfo, User } from "../types";
import { Button, EmptyState, ErrorNote, Notice, PageHeader, Panel, Spinner } from "../components/ui";

type GCResult = {
  project_id?: string;
  images_removed?: number;
  cache_pruned?: boolean;
  cache_reclaimed?: number;
  free_percent?: number;
  low_disk?: boolean;
};

export function SystemPage({ user }: { user: User }) {
  const [info, setInfo] = useState<SystemInfo | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [busy, setBusy] = useState("");
  const [gcResults, setGcResults] = useState<GCResult[]>([]);
  const restoreInput = useRef<HTMLInputElement>(null);

  useEffect(() => {
    api<SystemInfo>("/api/system/info")
      .then(setInfo)
      .catch((err) => setError(errorMessage(err)))
      .finally(() => setLoading(false));
  }, []);

  async function runGC() {
    setBusy("gc");
    setError("");
    setNotice("");
    try {
      const data = await api<{ results: GCResult[] | null }>("/api/gc", {
        method: "POST",
        body: JSON.stringify({}),
      });
      setGcResults(data.results || []);
      setNotice("Garbage collection finished.");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function exportState() {
    setBusy("export");
    try {
      await download("/api/state/export", "drydock.toml");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function restoreState(file: File) {
    if (
      !window.confirm(
        `Restore topology from ${file.name}? Projects are upserted. Env key names are restored, values require the CLI secret bundle.`,
      )
    ) {
      return;
    }
    setBusy("restore");
    setError("");
    setNotice("");
    try {
      const text = await file.text();
      const data = await api<{ projects: number; builds: number; routes: number; env_keys: number }>("/api/state/restore", {
        method: "POST",
        headers: { "Content-Type": "application/toml" },
        body: text,
      });
      setNotice(`Restored ${data.projects} projects, ${data.builds} builds and ${data.routes} routes.`);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
      if (restoreInput.current) restoreInput.current.value = "";
    }
  }

  if (loading) return <Spinner label="Loading system status" />;

  if (user.role !== "admin") {
    return (
      <>
        <PageHeader title="System & GC" description="Disk maintenance and state controls." />
        <EmptyState
          title="Administrator access required"
          description="Only instance administrators can run garbage collection or export and restore state."
        />
      </>
    );
  }

  return (
    <>
      <PageHeader
        title="System & GC"
        description="Maintenance for images, BuildKit cache and the declarative state mirror."
      />
      <div className="space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        {notice ? <Notice>{notice}</Notice> : null}

        <div className="grid gap-4 md:grid-cols-3">
          <div className="rounded-lg border border-zinc-800 bg-[#111113] p-4">
            <div className="text-[10px] font-medium uppercase tracking-wide text-zinc-500">Version</div>
            <div className="mt-1.5 text-sm tabular-nums text-zinc-200">{info?.version || "unknown"}</div>
          </div>
          <div className="rounded-lg border border-zinc-800 bg-[#111113] p-4">
            <div className="text-[10px] font-medium uppercase tracking-wide text-zinc-500">Panel domain</div>
            <div className="mt-1.5 truncate text-sm text-zinc-200">{info?.panel_domain || "Not configured"}</div>
          </div>
          <div className="rounded-lg border border-zinc-800 bg-[#111113] p-4">
            <div className="text-[10px] font-medium uppercase tracking-wide text-zinc-500">GitHub App</div>
            <div className="mt-1.5 text-sm text-zinc-200">{info?.github_connected ? "Connected" : "Not connected"}</div>
          </div>
        </div>

        <Panel
          title="Disk maintenance"
          description="Prune superseded images and unused BuildKit cache. The active image plus the last three deployment images are retained."
        >
          <Button variant="danger" icon={<RefreshCw className="size-4" aria-hidden="true" />} onClick={runGC} disabled={busy === "gc"}>
            {busy === "gc" ? "Collecting" : "Run Garbage Collection"}
          </Button>
          {gcResults.length > 0 ? (
            <div className="mt-4 overflow-hidden rounded-md border border-zinc-800">
              {gcResults.map((result, index) => (
                <div
                  key={`${result.project_id}-${index}`}
                  className="flex flex-wrap items-center justify-between gap-2 border-b border-zinc-800 px-3 py-2 text-xs last:border-b-0"
                >
                  <span className="tabular-nums text-zinc-300">{result.project_id || "all projects"}</span>
                  <span className="text-zinc-500">
                    {result.images_removed || 0} images removed
                    {result.cache_pruned ? `, cache pruned (${result.cache_reclaimed || 0} bytes)` : ""}
                    {typeof result.free_percent === "number" ? `, ${(result.free_percent * 100).toFixed(1)}% free` : ""}
                  </span>
                </div>
              ))}
            </div>
          ) : null}
        </Panel>

        <Panel
          title="State backup"
          description="Export deterministic topology without secrets, or restore a TOML file. Use the CLI for the encrypted secret bundle."
        >
          <div className="flex flex-wrap items-center gap-2">
            <Button variant="neutral" icon={<Download className="size-4" aria-hidden="true" />} onClick={exportState} disabled={busy === "export"}>
              Export drydock.toml
            </Button>
            <Button
              variant="update"
              icon={<Upload className="size-4" aria-hidden="true" />}
              onClick={() => restoreInput.current?.click()}
              disabled={busy === "restore"}
            >
              {busy === "restore" ? "Restoring" : "Restore TOML"}
            </Button>
            <input
              ref={restoreInput}
              type="file"
              accept=".toml,application/toml,text/plain"
              className="hidden"
              onChange={(event) => {
                const file = event.target.files?.[0];
                if (file) restoreState(file);
              }}
            />
          </div>
          <p className="mt-3 flex items-start gap-2 text-xs leading-5 text-zinc-500">
            <Database className="mt-0.5 size-3.5 shrink-0" aria-hidden="true" />
            Restore upserts projects and routes. It does not delete projects that are absent from the file.
          </p>
        </Panel>
      </div>
    </>
  );
}
