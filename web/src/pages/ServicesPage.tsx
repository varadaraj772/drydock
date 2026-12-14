import { useCallback, useEffect, useState } from "react";
import { Link2, Play, Plus, RefreshCw, RotateCw, Square, Trash2, Unlink } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { Project, Service } from "../types";
import {
  Button,
  EmptyState,
  ErrorNote,
  Field,
  Notice,
  PageHeader,
  Panel,
  Select,
  Spinner,
  TextInput,
} from "../components/ui";

type CreateForm = {
  engine: "postgres" | "redis" | "mongodb";
  name: string;
  image: string;
  username: string;
  password: string;
  database: string;
  memory: string;
  cpu: string;
  pids: string;
  expose: boolean;
};

const emptyForm: CreateForm = {
  engine: "postgres",
  name: "",
  image: "",
  username: "",
  password: "",
  database: "",
  memory: "",
  cpu: "",
  pids: "",
  expose: false,
};

function stateClass(state: string): string {
  if (state === "running") return "border-emerald-500/20 bg-emerald-500/10 text-emerald-300";
  if (state === "error") return "border-red-500/20 bg-red-500/10 text-red-300";
  if (state === "restarting") return "border-orange-500/20 bg-orange-500/10 text-orange-300";
  return "border-zinc-800 bg-zinc-900 text-zinc-400";
}

export function ServicesPage() {
  const [services, setServices] = useState<Service[]>([]);
  const [projects, setProjects] = useState<Project[]>([]);
  const [form, setForm] = useState<CreateForm>(emptyForm);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [links, setLinks] = useState<Record<string, string>>({});
  const [deleteVolumes, setDeleteVolumes] = useState<Record<string, boolean>>({});

  const load = useCallback(async () => {
    const [serviceData, projectData] = await Promise.all([
      api<{ services: Service[] | null }>("/api/services"),
      api<{ projects: Project[] | null }>("/api/projects"),
    ]);
    setServices(serviceData.services || []);
    setProjects(projectData.projects || []);
  }, []);

  useEffect(() => {
    let live = true;
    load()
      .catch((err) => {
        if (live) setError(errorMessage(err));
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
    };
  }, [load]);

  async function createService() {
    setBusy("create");
    setError("");
    setNotice("");
    try {
      const data = await api<{ service: Service; warning: string }>("/api/services", {
        method: "POST",
        body: JSON.stringify({
          engine: form.engine,
          name: form.name,
          image: form.image,
          username: form.username,
          password: form.password,
          database_name: form.database,
          memory_limit_mb: Number(form.memory || 0),
          cpu_cores: Number(form.cpu || 0),
          pids_limit: Number(form.pids || 0),
          expose_port: form.expose,
        }),
      });
      setForm(emptyForm);
      setNotice(`${data.service.name} created. ${data.warning}`);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function action(service: Service, verb: "start" | "stop" | "restart") {
    setBusy(`${verb}-${service.id}`);
    setError("");
    setNotice("");
    try {
      await api(`/api/services/${service.id}/${verb}`, { method: "POST" });
      const past = verb === "start" ? "started" : verb === "stop" ? "stopped" : "restarted";
      setNotice(`${service.name} ${past}.`);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function remove(service: Service) {
    const removeVolume = Boolean(deleteVolumes[service.id]);
    const label = removeVolume
      ? `Delete ${service.name} and its persistent volume?`
      : `Delete ${service.name}? The persistent volume will be kept.`;
    if (!window.confirm(label)) return;
    setBusy(`delete-${service.id}`);
    setError("");
    setNotice("");
    try {
      await api(`/api/services/${service.id}?delete_volume=${removeVolume}`, { method: "DELETE" });
      setNotice(`${service.name} deleted.`);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function link(service: Service) {
    const projectID = links[service.id];
    if (!projectID) return;
    setBusy(`link-${service.id}`);
    setError("");
    setNotice("");
    try {
      const data = await api<{ warning: string }>(`/api/projects/${projectID}/services`, {
        method: "POST",
        body: JSON.stringify({ service_id: service.id }),
      });
      setNotice(`${service.name} linked. ${data.warning}`);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function unlink(service: Service, projectID: string) {
    setBusy(`unlink-${service.id}-${projectID}`);
    setError("");
    setNotice("");
    try {
      await api(`/api/projects/${projectID}/services/${service.id}`, { method: "DELETE" });
      setNotice(`${service.name} unlinked.`);
      await load();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  const projectName = (id: string) => projects.find((project) => project.id === id)?.slug || id;

  return (
    <>
      <PageHeader
        title="Database services"
        description="Optional Postgres, Redis and MongoDB containers with persistent volumes and app links."
        actions={
          <Button
            variant="ghost"
            icon={<RefreshCw className="size-3.5" aria-hidden="true" />}
            onClick={() => load().catch((err) => setError(errorMessage(err)))}
          >
            Refresh
          </Button>
        }
      />

      <div className="space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        {notice ? <Notice>{notice}</Notice> : null}

        <Panel
          title="Create service"
          description="Services are opt-in. No database container runs until you create one."
        >
          <div className="grid gap-4 md:grid-cols-3">
            <Field label="Engine">
              <Select
                value={form.engine}
                onChange={(event) => setForm({ ...form, engine: event.target.value as CreateForm["engine"] })}
              >
                <option value="postgres">PostgreSQL</option>
                <option value="redis">Redis</option>
                <option value="mongodb">MongoDB</option>
              </Select>
            </Field>
            <Field label="Name" hint="Used in the internal hostname drydock-svc-NAME.">
              <TextInput
                value={form.name}
                onChange={(event) => setForm({ ...form, name: event.target.value.toLowerCase() })}
                placeholder="primary-db"
                className="font-mono"
              />
            </Field>
            <Field label="Image" hint="Optional tag override.">
              <TextInput
                value={form.image}
                onChange={(event) => setForm({ ...form, image: event.target.value })}
                placeholder={form.engine === "postgres" ? "postgres:18-alpine" : form.engine === "redis" ? "redis:8-alpine" : "mongo:8"}
                className="font-mono"
              />
            </Field>
            <Field label="Username">
              <TextInput
                value={form.username}
                onChange={(event) => setForm({ ...form, username: event.target.value })}
                placeholder={form.engine === "postgres" ? "postgres" : form.engine === "mongodb" ? "root" : "not used"}
              />
            </Field>
            <Field label="Password" hint="Leave blank to generate one. Passwords are never returned by the API.">
              <TextInput
                type="password"
                value={form.password}
                onChange={(event) => setForm({ ...form, password: event.target.value })}
                placeholder="Generated when blank"
              />
            </Field>
            <Field label="Database">
              <TextInput
                value={form.database}
                onChange={(event) => setForm({ ...form, database: event.target.value })}
                placeholder={form.name || "service name"}
              />
            </Field>
            <Field label="Memory limit (MB)">
              <TextInput
                type="number"
                min={0}
                value={form.memory}
                onChange={(event) => setForm({ ...form, memory: event.target.value })}
                placeholder="0"
                className="tabular-nums"
              />
            </Field>
            <Field label="CPU cores">
              <TextInput
                type="number"
                min={0}
                step={0.1}
                value={form.cpu}
                onChange={(event) => setForm({ ...form, cpu: event.target.value })}
                placeholder="0"
                className="tabular-nums"
              />
            </Field>
            <Field label="PIDs limit">
              <TextInput
                type="number"
                min={0}
                value={form.pids}
                onChange={(event) => setForm({ ...form, pids: event.target.value })}
                placeholder="0"
                className="tabular-nums"
              />
            </Field>
          </div>
          <div className="mt-4 flex flex-wrap items-center justify-between gap-3">
            <label className="flex cursor-pointer items-center gap-2 text-xs text-zinc-400">
              <input
                type="checkbox"
                checked={form.expose}
                onChange={(event) => setForm({ ...form, expose: event.target.checked })}
                className="size-4 rounded border-zinc-700 bg-zinc-900 accent-emerald-500"
              />
              Publish port on 127.0.0.1
            </label>
            <Button
              variant="create"
              icon={<Plus className="size-4" aria-hidden="true" />}
              onClick={createService}
              disabled={busy === "create" || !form.name}
            >
              {busy === "create" ? "Creating" : "Create service"}
            </Button>
          </div>
          <p className="mt-3 text-xs leading-5 text-zinc-500">
            Credential environment variables only initialize an empty data directory on first boot.
          </p>
        </Panel>

        {loading ? (
          <Spinner label="Loading services" />
        ) : services.length === 0 ? (
          <EmptyState
            title="No database services"
            description="Create a Postgres, Redis or MongoDB service when an app needs one. Links inject connection variables on the next deploy."
          />
        ) : (
          <div className="space-y-4">
            {services.map((service) => (
              <section key={service.id} className="rounded-lg border border-zinc-800 bg-[#111113] p-5">
                <div className="flex flex-wrap items-start justify-between gap-4">
                  <div className="min-w-0">
                    <div className="flex flex-wrap items-center gap-2">
                      <h2 className="text-sm font-semibold text-zinc-100">{service.name}</h2>
                      <span className={`rounded border px-2 py-0.5 text-xs font-medium ${stateClass(service.state)}`}>
                        {service.state}
                      </span>
                    </div>
                    <div className="mt-1 flex flex-wrap items-center gap-x-4 gap-y-1 text-xs text-zinc-500">
                      <span>{service.engine}</span>
                      <span className="font-mono">{service.image}</span>
                      <span className="font-mono">{service.host}:{service.port}</span>
                      {service.host_port ? <span className="font-mono">127.0.0.1:{service.host_port}</span> : null}
                    </div>
                  </div>
                  <div className="flex flex-wrap items-center gap-1">
                    <Button
                      variant="create"
                      className="h-8 px-2"
                      icon={<Play className="size-3.5" aria-hidden="true" />}
                      onClick={() => action(service, "start")}
                      disabled={busy === `start-${service.id}`}
                    >
                      Start
                    </Button>
                    <Button
                      variant="ghost"
                      className="h-8 px-2"
                      icon={<Square className="size-3.5" aria-hidden="true" />}
                      onClick={() => action(service, "stop")}
                      disabled={busy === `stop-${service.id}`}
                    >
                      Stop
                    </Button>
                    <Button
                      variant="update"
                      className="h-8 px-2"
                      icon={<RotateCw className="size-3.5" aria-hidden="true" />}
                      onClick={() => action(service, "restart")}
                      disabled={busy === `restart-${service.id}`}
                    >
                      Restart
                    </Button>
                  </div>
                </div>

                <div className="mt-4 grid gap-4 lg:grid-cols-2">
                  <div className="rounded-md border border-zinc-800 bg-[#18181B]/50 p-3">
                    <div className="text-xs font-medium text-zinc-300">Linked applications</div>
                    <div className="mt-2 space-y-1.5">
                      {service.linked_projects.length === 0 ? (
                        <div className="text-xs text-zinc-500">No linked applications.</div>
                      ) : (
                        service.linked_projects.map((projectID) => (
                          <div key={projectID} className="flex items-center justify-between gap-2 text-xs">
                            <span className="truncate text-zinc-400">{projectName(projectID)}</span>
                            <Button
                              variant="danger-ghost"
                              className="h-7 px-1.5"
                              icon={<Unlink className="size-3.5" aria-hidden="true" />}
                              onClick={() => unlink(service, projectID)}
                              disabled={busy === `unlink-${service.id}-${projectID}`}
                              aria-label={`Unlink ${service.name} from ${projectName(projectID)}`}
                            />
                          </div>
                        ))
                      )}
                    </div>
                    <div className="mt-3 flex items-center gap-2">
                      <Select
                        value={links[service.id] || ""}
                        onChange={(event) => setLinks({ ...links, [service.id]: event.target.value })}
                        className="h-8 text-xs"
                      >
                        <option value="">Select application</option>
                        {projects
                          .filter((project) => !service.linked_projects.includes(project.id))
                          .map((project) => (
                            <option key={project.id} value={project.id}>{project.slug}</option>
                          ))}
                      </Select>
                      <Button
                        variant="create"
                        className="h-8 shrink-0 px-2"
                        icon={<Link2 className="size-3.5" aria-hidden="true" />}
                        onClick={() => link(service)}
                        disabled={!links[service.id] || busy === `link-${service.id}`}
                      >
                        Link
                      </Button>
                    </div>
                  </div>

                  <div className="rounded-md border border-zinc-800 bg-[#18181B]/50 p-3">
                    <div className="text-xs font-medium text-zinc-300">Lifecycle</div>
                    <div className="mt-2 text-xs text-zinc-500">
                      {service.password_configured ? "Credentials encrypted at rest." : "Credentials are not configured."}
                    </div>
                    {service.status_error ? <div className="mt-1 text-xs text-red-400">{service.status_error}</div> : null}
                    <div className="mt-4 flex flex-wrap items-center justify-between gap-2 border-t border-zinc-800 pt-3">
                      <label className="flex cursor-pointer items-center gap-2 text-xs text-zinc-400">
                        <input
                          type="checkbox"
                          checked={Boolean(deleteVolumes[service.id])}
                          onChange={(event) => setDeleteVolumes({ ...deleteVolumes, [service.id]: event.target.checked })}
                          className="size-4 rounded border-zinc-700 bg-zinc-900 accent-red-500"
                        />
                        Delete persistent volume
                      </label>
                      <Button
                        variant="danger"
                        className="h-8 px-2"
                        icon={<Trash2 className="size-3.5" aria-hidden="true" />}
                        onClick={() => remove(service)}
                        disabled={busy === `delete-${service.id}`}
                      >
                        Delete
                      </Button>
                    </div>
                  </div>
                </div>
              </section>
            ))}
          </div>
        )}
      </div>
    </>
  );
}
