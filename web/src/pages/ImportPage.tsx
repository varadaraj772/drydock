import { useRef, useState } from "react";
import { FileCode2, Play, RefreshCw, Upload } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { ComposePreview } from "../types";
import {
  Button,
  EmptyState,
  ErrorNote,
  Field,
  Notice,
  PageHeader,
  Panel,
  Spinner,
  TextArea,
  TextInput,
} from "../components/ui";

const sample = `services:
  web:
    image: ghcr.io/example/app:latest
    ports:
      - "3000:3000"
    environment:
      NODE_ENV: production
  db:
    image: postgres:18-alpine
    environment:
      POSTGRES_USER: app
      POSTGRES_PASSWORD: change-me
    volumes:
      - db-data:/var/lib/postgresql
`;

export function ImportPage() {
  const [compose, setCompose] = useState(sample);
  const [domainSuffix, setDomainSuffix] = useState("");
  const [preview, setPreview] = useState<ComposePreview | null>(null);
  const [loading, setLoading] = useState(false);
  const [applying, setApplying] = useState(false);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const fileInput = useRef<HTMLInputElement>(null);

  async function runPreview() {
    setLoading(true);
    setError("");
    setNotice("");
    try {
      const data = await api<{ preview: ComposePreview }>("/api/compose/preview", {
        method: "POST",
        body: JSON.stringify({ compose, domain_suffix: domainSuffix }),
      });
      setPreview(data.preview);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setLoading(false);
    }
  }

  async function apply() {
    if (!preview) return;
    if (
      !window.confirm(
        `Import ${preview.services?.length || 0} applications and ${preview.addons?.length || 0} database services? Existing names are reused.`,
      )
    ) {
      return;
    }
    setApplying(true);
    setError("");
    setNotice("");
    try {
      const data = await api<{
        result: { projects: string[] | null; services: string[] | null; env_vars: number; warnings: string[] | null };
      }>("/api/compose/apply", {
        method: "POST",
        body: JSON.stringify({ compose, domain_suffix: domainSuffix }),
      });
      setNotice(
        `Imported ${data.result.projects?.length || 0} projects, ${data.result.services?.length || 0} services and ${data.result.env_vars || 0} environment variables.`,
      );
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setApplying(false);
    }
  }

  async function loadFile(file: File) {
    try {
      setCompose(await file.text());
      setPreview(null);
      setNotice(`Loaded ${file.name}.`);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      if (fileInput.current) fileInput.current.value = "";
    }
  }

  return (
    <>
      <PageHeader
        title="Import Compose"
        description="Preview a Docker Compose file before creating projects, encrypted environment variables and optional database services."
        actions={
          <Button
            variant="neutral"
            icon={<Upload className="size-4" aria-hidden="true" />}
            onClick={() => fileInput.current?.click()}
          >
            Load file
          </Button>
        }
      />
      <input
        ref={fileInput}
        type="file"
        accept=".yml,.yaml,text/yaml,text/plain"
        className="hidden"
        onChange={(event) => {
          const file = event.target.files?.[0];
          if (file) loadFile(file);
        }}
      />

      <div className="space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        {notice ? <Notice>{notice}</Notice> : null}

        <Panel
          title="Compose document"
          description="Parsing is read-only. Nothing is created until you run the import."
        >
          <TextArea
            rows={16}
            value={compose}
            onChange={(event) => {
              setCompose(event.target.value);
              setPreview(null);
            }}
            className="font-mono text-xs leading-5"
            spellCheck={false}
          />
          <div className="mt-4 grid gap-3 md:grid-cols-[1fr_auto] md:items-end">
            <Field label="Domain suffix" hint="Optional. Generated routes use SERVICE.SUFFIX.">
              <TextInput
                value={domainSuffix}
                onChange={(event) => setDomainSuffix(event.target.value)}
                placeholder="apps.example.com"
                className="font-mono"
              />
            </Field>
            <Button
              variant="create"
              icon={<RefreshCw className="size-4" aria-hidden="true" />}
              onClick={runPreview}
              disabled={loading || !compose.trim()}
            >
              {loading ? "Previewing" : "Preview"}
            </Button>
          </div>
        </Panel>

        {loading ? (
          <Spinner label="Parsing compose file" />
        ) : preview ? (
          <Panel
            title="Preview"
            description="Environment values are intentionally hidden. Keys are imported with encrypted values."
            actions={
              <Button
                variant="update"
                icon={<Play className="size-4" aria-hidden="true" />}
                onClick={apply}
                disabled={applying}
              >
                {applying ? "Importing" : "Apply import"}
              </Button>
            }
          >
            <div className="space-y-4">
              <div>
                <h3 className="text-xs font-medium uppercase tracking-wide text-zinc-500">Applications</h3>
                {(preview.services || []).length === 0 ? (
                  <div className="mt-2 text-xs text-zinc-500">No application services.</div>
                ) : (
                  <div className="mt-2 space-y-2">
                    {(preview.services || []).map((service) => (
                      <div key={service.name} className="rounded-md border border-zinc-800 bg-zinc-900/40 p-3">
                        <div className="flex flex-wrap items-center gap-2">
                          <FileCode2 className="size-3.5 text-zinc-500" aria-hidden="true" />
                          <span className="text-xs font-medium text-zinc-200">{service.name}</span>
                          <span className="rounded border border-zinc-800 bg-zinc-900 px-1.5 py-0.5 text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                            {service.source_type}
                          </span>
                        </div>
                        <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-zinc-500">
                          {service.image ? <span className="font-mono">{service.image}</span> : null}
                          {service.build ? (
                            <span className="font-mono">
                              build {service.build_context || "."} / {service.dockerfile || "Dockerfile"}
                            </span>
                          ) : null}
                          <span>port {service.container_port}</span>
                          {service.environment?.length ? <span>env {service.environment.join(", ")}</span> : null}
                          {service.memory_mb ? <span>{service.memory_mb} MB</span> : null}
                          {service.cpus ? <span>{service.cpus} CPU</span> : null}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
              <div>
                <h3 className="text-xs font-medium uppercase tracking-wide text-zinc-500">Database services</h3>
                {(preview.addons || []).length === 0 ? (
                  <div className="mt-2 text-xs text-zinc-500">No database add-ons.</div>
                ) : (
                  <div className="mt-2 space-y-2">
                    {(preview.addons || []).map((addon) => (
                      <div key={addon.name} className="rounded-md border border-zinc-800 bg-zinc-900/40 p-3">
                        <div className="flex flex-wrap items-center gap-2">
                          <span className="text-xs font-medium text-zinc-200">{addon.name}</span>
                          <span className="rounded border border-zinc-800 bg-zinc-900 px-1.5 py-0.5 text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                            {addon.engine}
                          </span>
                          <span className="font-mono text-[11px] text-zinc-500">{addon.image}</span>
                        </div>
                        <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-[11px] text-zinc-500">
                          {addon.environment?.length ? <span>env {addon.environment.join(", ")}</span> : null}
                          {addon.memory_mb ? <span>{addon.memory_mb} MB</span> : null}
                          {addon.cpus ? <span>{addon.cpus} CPU</span> : null}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
              {(preview.warnings || []).length > 0 ? (
                <div className="rounded-md border border-orange-500/20 bg-orange-500/10 p-3 text-xs text-orange-300">
                  {(preview.warnings || []).map((warning) => (
                    <div key={warning}>{warning}</div>
                  ))}
                </div>
              ) : null}
            </div>
          </Panel>
        ) : (
          <EmptyState
            title="No preview yet"
            description="Paste a compose file or load one, then run Preview to see applications and database add-ons."
          />
        )}
      </div>
    </>
  );
}
