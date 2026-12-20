import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import {
  Box,
  Cpu,
  Database,
  Globe2,
  HardDrive,
  LayoutTemplate,
  MemoryStick,
  Play,
  RefreshCw,
} from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { AppTemplate, TemplateDeployResponse } from "../types";
import {
  Button,
  ErrorNote,
  Field,
  Notice,
  PageHeader,
  Panel,
  Spinner,
  TextInput,
} from "../components/ui";

function envValueLabel(value: string): string {
  if (value.startsWith("{{secret:")) return "generated secret";
  return value;
}

export function TemplatesPage() {
  const [templates, setTemplates] = useState<AppTemplate[]>([]);
  const [selectedID, setSelectedID] = useState("");
  const [name, setName] = useState("");
  const [domain, setDomain] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [deployed, setDeployed] = useState<{ id: string; name: string } | null>(null);

  async function load() {
    setError("");
    try {
      const data = await api<{ templates: AppTemplate[] | null }>("/api/templates");
      const list = data.templates || [];
      setTemplates(list);
      if (!selectedID && list.length > 0) {
        chooseTemplate(list[0]);
      }
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => {
    let live = true;
    api<{ templates: AppTemplate[] | null }>("/api/templates")
      .then((data) => {
        if (!live) return;
        const list = data.templates || [];
        setTemplates(list);
        if (list.length > 0) {
          setSelectedID(list[0].id);
          setName(list[0].name);
        }
      })
      .catch((err) => {
        if (live) setError(errorMessage(err));
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
    };
  }, []);

  function chooseTemplate(template: AppTemplate) {
    setSelectedID(template.id);
    setName(template.name);
    setDomain("");
    setNotice("");
    setDeployed(null);
  }

  const selected = templates.find((template) => template.id === selectedID) || null;

  async function deploy() {
    if (!selected) return;
    setBusy(true);
    setError("");
    setNotice("");
    setDeployed(null);
    try {
      const result = await api<TemplateDeployResponse>(`/api/templates/${selected.id}/deploy`, {
        method: "POST",
        body: JSON.stringify({ name, domain }),
      });
      const addonSummary =
        (result.addons || []).length > 0
          ? ` Linked add-ons: ${(result.addons || []).map((addon) => addon.name).join(", ")}.`
          : "";
      setNotice(`Template ${selected.name} deployed as project ${result.project.slug}.${addonSummary}`);
      setDeployed({ id: result.project.id, name: result.project.name });
      setName(selected.name);
      setDomain("");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  if (loading && templates.length === 0) {
    return <Spinner label="Loading templates" />;
  }

  return (
    <>
      <PageHeader
        title="Templates"
        description="Deploy curated single-node apps with encrypted defaults, optional database add-ons and standard blue/green rollouts."
        actions={
          <Button
            variant="ghost"
            icon={<RefreshCw className="size-4" aria-hidden="true" />}
            onClick={() => load()}
          >
            Refresh
          </Button>
        }
      />

      <div className="space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        {notice ? (
          <div className="space-y-2">
            <Notice>{notice}</Notice>
            {deployed ? (
              <Link
                to={`/projects/${deployed.id}`}
                className="inline-flex text-[13px] font-medium text-indigo-400 hover:text-indigo-300"
              >
                Open project {deployed.name}
              </Link>
            ) : null}
          </div>
        ) : null}

        <div className="grid items-start gap-6 lg:grid-cols-[minmax(0,1fr)_360px]">
          <div className="grid gap-4 md:grid-cols-2">
            {templates.map((template) => {
              const active = template.id === selectedID;
              return (
                <article
                  key={template.id}
                  className={`flex flex-col rounded-lg border bg-[#111113] p-5 transition-colors ${
                    active ? "border-indigo-500/50" : "border-zinc-800 hover:border-zinc-700"
                  }`}
                >
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <div className="flex flex-wrap items-center gap-2">
                        <h2 className="text-sm font-semibold text-zinc-100">{template.name}</h2>
                        <span className="rounded border border-zinc-800 bg-zinc-900 px-2 py-0.5 text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                          {template.category}
                        </span>
                      </div>
                      <p className="mt-1.5 text-xs leading-5 text-zinc-500">{template.description}</p>
                    </div>
                  </div>

                  <div className="mt-4 space-y-2 text-xs text-zinc-400">
                    <div className="flex items-center gap-2">
                      <Box className="size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
                      <span className="truncate font-mono text-zinc-400">{template.image}</span>
                    </div>
                    <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-zinc-500">
                      <span className="inline-flex items-center gap-1">
                        <MemoryStick className="size-3.5" aria-hidden="true" />
                        {template.memory_limit_mb} MB
                      </span>
                      <span className="inline-flex items-center gap-1">
                        <Cpu className="size-3.5" aria-hidden="true" />
                        {template.cpu_cores} CPU
                      </span>
                      <span>PIDs {template.pids_limit}</span>
                      <span>Port {template.port}</span>
                    </div>
                    <div className="flex items-start gap-2">
                      <Globe2 className="mt-0.5 size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
                      <span>
                        Health {template.health_path}
                        {template.volumes.length > 0 ? ` / Volume ${template.volumes.join(", ")}` : ""}
                      </span>
                    </div>
                    {template.required_addons.length > 0 ? (
                      <div className="flex items-start gap-2">
                        <Database className="mt-0.5 size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
                        <span>Requires {template.required_addons.join(", ")} add-on</span>
                      </div>
                    ) : null}
                    {(template.cap_add || []).length > 0 ? (
                      <div className="text-zinc-500">
                        Cap add: <span className="font-mono text-zinc-400">{(template.cap_add || []).join(", ")}</span>
                      </div>
                    ) : null}
                    <div className="flex items-start gap-2">
                      <HardDrive className="mt-0.5 size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
                      <span className="font-mono text-[11px] text-zinc-500">
                        {Object.keys(template.env_defaults).join(", ")}
                      </span>
                    </div>
                  </div>

                  <div className="mt-auto flex justify-end pt-4">
                    <Button
                      variant={active ? "neutral" : "ghost"}
                      className="h-8 px-2.5"
                      icon={<LayoutTemplate className="size-3.5" aria-hidden="true" />}
                      onClick={() => chooseTemplate(template)}
                    >
                      {active ? "Selected" : "Configure"}
                    </Button>
                  </div>
                </article>
              );
            })}
          </div>

          <Panel
            title="Deploy template"
            description="Set a project name and optional hostname. Empty domains default to the project slug on localhost."
            className="lg:sticky lg:top-8"
          >
            {!selected ? (
              <div className="text-xs text-zinc-500">Select a template to configure a deployment.</div>
            ) : (
              <div className="space-y-4">
                <div>
                  <div className="text-sm font-semibold text-zinc-100">{selected.name}</div>
                  <div className="mt-1 font-mono text-[11px] text-zinc-500">{selected.image}</div>
                </div>
                <div className="grid grid-cols-2 gap-3 text-xs text-zinc-400">
                  <div className="rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-zinc-600">Memory</div>
                    <div className="mt-0.5 tabular-nums text-zinc-200">{selected.memory_limit_mb} MB</div>
                  </div>
                  <div className="rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-zinc-600">CPU / PIDs</div>
                    <div className="mt-0.5 tabular-nums text-zinc-200">
                      {selected.cpu_cores} / {selected.pids_limit}
                    </div>
                  </div>
                  <div className="rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-zinc-600">Port</div>
                    <div className="mt-0.5 tabular-nums text-zinc-200">{selected.port}</div>
                  </div>
                  <div className="rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2">
                    <div className="text-[10px] uppercase tracking-wide text-zinc-600">Health</div>
                    <div className="mt-0.5 truncate font-mono text-zinc-200">{selected.health_path}</div>
                  </div>
                </div>

                <div className="space-y-1 text-xs text-zinc-500">
                  <div>
                    <span className="text-zinc-400">Volumes:</span>{" "}
                    {selected.volumes.length > 0 ? selected.volumes.join(", ") : "none"}
                  </div>
                  <div>
                    <span className="text-zinc-400">Add-ons:</span>{" "}
                    {selected.required_addons.length > 0 ? selected.required_addons.join(", ") : "none"}
                  </div>
                  <div>
                    <span className="text-zinc-400">Cap add:</span>{" "}
                    {(selected.cap_add || []).length > 0
                      ? (selected.cap_add || []).join(", ")
                      : "none (all capabilities dropped)"}
                  </div>
                </div>

                <div className="rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2.5">
                  <div className="text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                    Environment defaults
                  </div>
                  <div className="mt-2 space-y-1 font-mono text-[11px] text-zinc-400">
                    {Object.entries(selected.env_defaults).map(([key, value]) => (
                      <div key={key} className="truncate">
                        {key}={envValueLabel(value)}
                      </div>
                    ))}
                  </div>
                </div>

                <Field label="Project name" required>
                  <TextInput
                    value={name}
                    onChange={(event) => setName(event.target.value)}
                    placeholder="My app"
                  />
                </Field>
                <Field label="Domain" hint="Optional. Leave blank to use the project slug on localhost.">
                  <TextInput
                    value={domain}
                    onChange={(event) => setDomain(event.target.value)}
                    placeholder="app.example.com"
                    className="font-mono"
                  />
                </Field>
                <Button
                  variant="create"
                  className="w-full"
                  icon={<Play className="size-4" aria-hidden="true" />}
                  onClick={deploy}
                  disabled={busy || !name.trim()}
                >
                  {busy ? "Deploying" : "Deploy template"}
                </Button>
              </div>
            )}
          </Panel>
        </div>
      </div>
    </>
  );
}
