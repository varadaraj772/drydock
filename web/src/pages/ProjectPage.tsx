import { useCallback, useEffect, useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import {
  ArrowLeft,
  ArrowUpRight,
  Check,
  ChevronRight,
  Copy,
  Download,
  FolderGit2,
  GitBranch,
  Globe2,
  KeyRound,
  Play,
  Plus,
  RefreshCw,
  RotateCcw,
  SlidersHorizontal,
  Terminal,
  Trash2,
  Workflow,
} from "lucide-react";
import { api, ApiError, apiText, download, errorMessage } from "../lib/api";
import {
  deploymentFailure,
  deploymentTrigger,
  formatBytes,
  formatDuration,
  relativeTime,
  shortCommit,
  shortImage,
} from "../lib/format";
import type { Deployment, DomainCheckReport, EnvKey, Project, Registry } from "../types";
import {
  Button,
  EmptyState,
  ErrorNote,
  Field,
  Notice,
  Panel,
  Select,
  Spinner,
  StatusLabel,
  TextInput,
} from "../components/ui";
import { LogPanel } from "../components/LogPanel";
import { ProjectMetrics } from "../components/ProjectMetrics";

type ConfigForm = {
  host: string;
  autoDeploy: boolean;
  sourceType: "git" | "image";
  imageRef: string;
  registryId: string;
  mode: string;
  dockerfilePath: string;
  installCmd: string;
  buildCmd: string;
  startCmd: string;
  outputDir: string;
  healthPath: string;
  containerPort: number;
  memoryMB: number;
  cpu: number;
  pidsLimit: number;
  webhookBranch: string;
  webhookSecret: string;
  buildMemoryMB: number;
};

type Tab = "deployments" | "logs" | "environment" | "domains" | "build";

const tabs: { id: Tab; label: string; icon: typeof Terminal }[] = [
  { id: "deployments", label: "Deployments", icon: Workflow },
  { id: "logs", label: "Live Logs", icon: Terminal },
  { id: "environment", label: "Environment", icon: KeyRound },
  { id: "domains", label: "Domains & Routing", icon: Globe2 },
  { id: "build", label: "Build & Health", icon: SlidersHorizontal },
];

function formFrom(project: Project): ConfigForm {
  return {
    host: project.route?.host || "",
    autoDeploy: project.auto_deploy,
    sourceType: project.source_type || "git",
    imageRef: project.image_ref || "",
    registryId: project.registry_id || "",
    mode: project.build.mode || "remote",
    dockerfilePath: project.build.dockerfile_path || "Dockerfile",
    installCmd: project.build.install_cmd || "",
    buildCmd: project.build.build_cmd || "",
    startCmd: project.build.start_cmd || "",
    outputDir: project.build.output_dir || "",
    healthPath: project.build.health_path || "/",
    containerPort: project.build.container_port || 3000,
    memoryMB: Math.max(
      1,
      Math.round(
        project.build.memory_limit_mb ||
          (project.build.memory_bytes || 536870912) / (1024 * 1024),
      ),
    ),
    cpu: project.build.cpu_cores || (project.build.nano_cpus || 1000000000) / 1000000000,
    pidsLimit: project.build.pids_limit || 0,
    webhookBranch: project.webhook_branch || "",
    webhookSecret: "",
    buildMemoryMB: project.build.build_memory_limit_mb || 0,
  };
}

export function ProjectPage() {
  const { id = "" } = useParams();
  const navigate = useNavigate();
  const [project, setProject] = useState<Project | null>(null);
  const [deployments, setDeployments] = useState<Deployment[]>([]);
  const [envKeys, setEnvKeys] = useState<EnvKey[]>([]);
  const [registries, setRegistries] = useState<Registry[]>([]);
  const [domainReport, setDomainReport] = useState<DomainCheckReport | null>(null);
  const [domainBusy, setDomainBusy] = useState(false);
  const [expectedIPs, setExpectedIPs] = useState("");
  const [form, setForm] = useState<ConfigForm | null>(null);
  const [tab, setTab] = useState<Tab>("deployments");
  const [selectedDeploymentId, setSelectedDeploymentId] = useState("");
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");
  const [envName, setEnvName] = useState("");
  const [envValue, setEnvValue] = useState("");
  const [envBuild, setEnvBuild] = useState(false);
  const [workflow, setWorkflow] = useState("");
  const [workflowError, setWorkflowError] = useState("");
  const [workflowLoading, setWorkflowLoading] = useState(false);
  const [workflowCopied, setWorkflowCopied] = useState(false);

  const loadProject = useCallback(async () => {
    const data = await api<{ project: Project }>(`/api/projects/${id}`);
    setProject(data.project);
    setForm((current) => current || formFrom(data.project));
  }, [id]);

  const loadDeployments = useCallback(async () => {
    const data = await api<{ deployments: Deployment[] | null }>(`/api/projects/${id}/deployments?limit=30`);
    setDeployments(data.deployments || []);
  }, [id]);

  const loadEnv = useCallback(async () => {
    const data = await api<{ env: EnvKey[] | null }>(`/api/projects/${id}/env`);
    setEnvKeys(data.env || []);
  }, [id]);

  const loadRegistries = useCallback(async () => {
    try {
      const data = await api<{ registries: Registry[] | null }>("/api/registries");
      setRegistries(data.registries || []);
    } catch {
      setRegistries([]);
    }
  }, []);

  const reload = useCallback(async () => {
    await Promise.all([loadProject(), loadDeployments(), loadEnv()]);
  }, [loadProject, loadDeployments, loadEnv]);

  useEffect(() => {
    setForm(null);
    setProject(null);
    setTab("deployments");
    setSelectedDeploymentId("");
  }, [id]);

  useEffect(() => {
    let live = true;
    setLoading(true);
    Promise.all([loadProject(), loadDeployments(), loadEnv(), loadRegistries()])
      .catch((err) => {
        if (live) setError(errorMessage(err));
      })
      .finally(() => {
        if (live) setLoading(false);
      });
    return () => {
      live = false;
    };
  }, [loadProject, loadDeployments, loadEnv, loadRegistries]);

  useEffect(() => {
    if (selectedDeploymentId || deployments.length === 0) return;
    const active = deployments.find((deployment) => deployment.status === "ACTIVE") || deployments[0];
    setSelectedDeploymentId(active.id);
  }, [deployments, selectedDeploymentId]);

  const inProgress = deployments.some((deployment) =>
    ["QUEUED", "BUILDING", "PULLING", "STARTING_CANDIDATE", "HEALTH_CHECKING", "SWITCHING_PROXY", "DRAINING_OLD"].includes(deployment.status),
  );
  useEffect(() => {
    if (!inProgress) return;
    const timer = window.setInterval(() => {
      Promise.all([loadProject(), loadDeployments()]).catch(() => undefined);
    }, 5000);
    return () => window.clearInterval(timer);
  }, [inProgress, loadProject, loadDeployments]);

  useEffect(() => {
    let live = true;
    if (tab !== "domains" || !project || project.build.mode !== "remote") {
      setWorkflow("");
      setWorkflowError("");
      setWorkflowLoading(false);
      return;
    }
    setWorkflowLoading(true);
    setWorkflowError("");
    apiText(`/api/projects/${project.id}/workflow`)
      .then((value) => {
        if (live) setWorkflow(value);
      })
      .catch((err) => {
        if (live) setWorkflowError(errorMessage(err));
      })
      .finally(() => {
        if (live) setWorkflowLoading(false);
      });
    return () => {
      live = false;
    };
  }, [tab, project?.id, project?.build.mode]);

  async function deploy() {
    setBusy("deploy");
    setError("");
    setNotice("");
    try {
      const result = await api<{ deployment: Deployment }>(`/api/projects/${id}/deployments`, {
        method: "POST",
        body: JSON.stringify({ commit_sha: "" }),
      });
      setNotice("Deployment queued. Live output is available below.");
      if (result.deployment?.id) setSelectedDeploymentId(result.deployment.id);
      setTab("logs");
      await reload();
    } catch (err) {
      if (err instanceof ApiError && err.code === "remote_build") {
        setNotice("This project builds in GitHub Actions. Copy the workflow, add the repository secrets, then push a commit.");
        setTab("domains");
      } else {
        setError(errorMessage(err));
      }
    } finally {
      setBusy("");
    }
  }

  async function deployImage() {
    if (!form) return;
    setBusy("deploy-image");
    setError("");
    setNotice("");
    try {
      const result = await api<{ deployment: Deployment }>(`/api/projects/${id}/deploy-image`, {
        method: "POST",
        body: JSON.stringify({ image_ref: form.imageRef }),
      });
      setNotice("Image deployment queued through the blue/green release path.");
      if (result.deployment?.id) setSelectedDeploymentId(result.deployment.id);
      setTab("logs");
      await reload();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function reloadConfig() {
    setBusy("reload-config");
    setError("");
    setNotice("");
    try {
      const result = await api<{ deployment: Deployment }>(`/api/projects/${id}/reload`, { method: "POST" });
      setNotice("Config reload queued on the active local image.");
      if (result.deployment?.id) setSelectedDeploymentId(result.deployment.id);
      setTab("logs");
      await reload();
    } catch (err) {
      if (err instanceof ApiError && err.code === "no_local_image") {
        setError("This project has no active or checkpointed local image yet. Deploy it once before reloading config.");
      } else {
        setError(errorMessage(err));
      }
    } finally {
      setBusy("");
    }
  }

  async function checkDomain() {
    const domain = form?.host?.trim();
    if (!domain) {
      setError("Set a route host before running a domain check.");
      return;
    }
    setDomainBusy(true);
    setError("");
    setNotice("");
    try {
      const expected = expectedIPs.trim();
      const query = new URLSearchParams({ domain });
      if (expected) query.set("expected_ips", expected);
      const report = await api<DomainCheckReport>(`/api/domains/check?${query.toString()}`);
      setDomainReport(report);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setDomainBusy(false);
    }
  }

  async function saveConfig() {
    if (!project || !form) return;
    setBusy("save");
    setError("");
    setNotice("");
    try {
      const data = await api<{ project: Project }>(`/api/projects/${id}`, {
        method: "PATCH",
        body: JSON.stringify({
          name: project.name,
          slug: project.slug,
          repo_url: project.repo_url,
          repo_full_name: project.repo_full_name,
          branch: project.branch,
          installation_id: project.installation_id,
          auto_deploy: form.autoDeploy,
          webhook_branch: form.webhookBranch,
          ...(form.webhookSecret ? { webhook_secret: form.webhookSecret } : {}),
          source_type: form.sourceType,
          image_ref: form.imageRef,
          registry_id: form.registryId,
          host: form.host,
          build_mode: form.mode,
          dockerfile_path: form.dockerfilePath,
          install_cmd: form.installCmd,
          build_cmd: form.buildCmd,
          start_cmd: form.startCmd,
          output_dir: form.outputDir,
          health_path: form.healthPath,
          container_port: Number(form.containerPort),
          memory_limit_mb: Math.round(Number(form.memoryMB)),
          cpu_cores: Number(form.cpu),
          pids_limit: Math.round(Number(form.pidsLimit)),
          build_memory_limit_mb: Math.round(Number(form.buildMemoryMB)),
        }),
      });
      setProject(data.project);
      setForm(formFrom(data.project));
      setNotice("Project settings saved.");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function rollback(deployment?: Deployment) {
    if (!deployment) return;
    if (!window.confirm(`Roll back to ${shortCommit(deployment.commit_sha)}? Drydock will start a new release using this image.`)) return;
    setBusy(`rollback-${deployment.id}`);
    setError("");
    setNotice("");
    try {
      const result = await api<{ deployment: Deployment }>(`/api/deployments/${deployment.id}/rollback`, { method: "POST" });
      setNotice("Rollback queued through the normal blue/green release path.");
      if (result.deployment?.id) setSelectedDeploymentId(result.deployment.id);
      setTab("logs");
      await reload();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function rollbackProject() {
    if (!project) return;
    if (!project.previous_healthy_image_ref) {
      setError("No previous healthy image is available for this project.");
      return;
    }
    if (!window.confirm(`Roll back ${project.name} to its previous healthy image?`)) return;
    setBusy("rollback-project");
    setError("");
    setNotice("");
    try {
      const result = await api<{ deployment: Deployment }>(`/api/projects/${project.id}/rollback`, { method: "POST" });
      setNotice("Rollback queued from the previous healthy image.");
      if (result.deployment?.id) setSelectedDeploymentId(result.deployment.id);
      setTab("logs");
      await reload();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function removeProject() {
    if (!project) return;
    if (!window.confirm(`Delete ${project.name}? The Caddy route and Drydock records are removed. Images are pruned separately.`)) return;
    setBusy("delete");
    try {
      await api(`/api/projects/${project.id}`, { method: "DELETE" });
      navigate("/");
    } catch (err) {
      setError(errorMessage(err));
      setBusy("");
    }
  }

  async function saveEnv() {
    if (!envName.trim()) {
      setError("Environment variable name is required.");
      return;
    }
    setBusy("env");
    setError("");
    try {
      await api(`/api/projects/${id}/env/${encodeURIComponent(envName.trim())}`, {
        method: "PUT",
        body: JSON.stringify({ value: envValue, build_time: envBuild }),
      });
      setEnvName("");
      setEnvValue("");
      setEnvBuild(false);
      await loadEnv();
      setNotice("Environment variable saved. Values are never returned by the API.");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function deleteEnv(key: string) {
    if (!window.confirm(`Delete environment variable ${key}?`)) return;
    setBusy(`env-${key}`);
    try {
      await api(`/api/projects/${id}/env/${encodeURIComponent(key)}`, { method: "DELETE" });
      await loadEnv();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function copyWorkflow() {
    try {
      await navigator.clipboard.writeText(workflow);
      setWorkflowCopied(true);
      window.setTimeout(() => setWorkflowCopied(false), 1600);
    } catch {
      setWorkflowError("Could not copy the workflow to the clipboard.");
    }
  }

  if (loading) return <Spinner label="Loading project" />;
  if (!project || !form) {
    return (
      <div>
        <Link to="/projects" className="mb-5 inline-flex items-center gap-1 text-sm text-zinc-500 hover:text-zinc-200">
          <ArrowLeft className="size-4" aria-hidden="true" /> Projects
        </Link>
        <ErrorNote>{error || "Project not found."}</ErrorNote>
      </div>
    );
  }

  const active = project.active_deployment;
  const selectedDeployment = deployments.find((deployment) => deployment.id === selectedDeploymentId) || deployments[0];
  const saveButton = (
    <Button variant="update" onClick={saveConfig} disabled={busy === "save"}>
      {busy === "save" ? "Saving" : "Save Changes"}
    </Button>
  );

  return (
    <>
      <div className="sticky top-14 z-20 -mx-4 border-b border-zinc-800 bg-zinc-950/95 px-4 pb-4 pt-4 backdrop-blur sm:-mx-6 sm:px-6 md:top-0">
        <div className="mb-3 flex items-center gap-1.5 text-[11px] text-zinc-500">
          <Link to="/projects" className="transition-colors hover:text-zinc-300">Projects</Link>
          <ChevronRight className="size-3" aria-hidden="true" />
          <span className="text-zinc-500">{project.slug}</span>
        </div>
        <div className="flex flex-col gap-4 sm:flex-row sm:flex-wrap sm:items-start sm:justify-between md:flex-nowrap">
          <div className="min-w-0 sm:flex-1">
            <div className="flex flex-wrap items-center gap-2.5">
              <h1 className="truncate text-xl font-semibold tracking-tight text-zinc-50">{project.name}</h1>
              <StatusLabel status={active?.status} />
            </div>
            <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1.5 text-[11px] text-zinc-500">
              <span className="inline-flex min-w-0 items-center gap-1.5">
                <FolderGit2 className="size-3 shrink-0" aria-hidden="true" />
                <span className="truncate">{project.repo_full_name || "Manual image deployment"}</span>
              </span>
              <span className="inline-flex items-center gap-1.5">
                <GitBranch className="size-3" aria-hidden="true" />
                <span className="font-medium text-zinc-400">{project.branch}</span>
              </span>
              {project.route?.host ? (
                <a
                  href={`https://${project.route.host}`}
                  target="_blank"
                  rel="noreferrer"
                  className="inline-flex min-w-0 items-center gap-1.5 transition-colors hover:text-indigo-300"
                >
                  <Globe2 className="size-3 shrink-0" aria-hidden="true" />
                  <span className="truncate">{project.route.host}</span>
                  <ArrowUpRight className="size-3 shrink-0" aria-hidden="true" />
                </a>
              ) : null}
              <span>{project.build.mode === "remote" ? "Remote CI build" : "Local build"}</span>
            </div>
          </div>
          <div className="flex shrink-0 flex-wrap items-center justify-end gap-2">
            <Button
              variant="update"
              icon={<RefreshCw className="size-4" aria-hidden="true" />}
              onClick={reloadConfig}
              disabled={busy === "reload-config"}
              title="Reload environment variables and secrets on the active local image"
            >
              {busy === "reload-config" ? "Reloading" : "Reload Config"}
            </Button>
            <Button
              variant="danger"
              icon={<RotateCcw className="size-4" aria-hidden="true" />}
              onClick={rollbackProject}
              disabled={!project.previous_healthy_image_ref || busy === "rollback-project"}
              title={project.previous_healthy_image_ref ? "Roll back to the previous healthy image" : "No previous healthy image is recorded"}
            >
              Rollback
            </Button>
            <Button
              variant="create"
              icon={<Play className="size-4" aria-hidden="true" />}
              onClick={deploy}
              disabled={busy === "deploy"}
            >
              {busy === "deploy" ? "Queuing" : "Deploy"}
            </Button>
          </div>
        </div>
      </div>

      <div className="mt-6 space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        {notice ? <Notice>{notice}</Notice> : null}

        <div className="no-scrollbar flex gap-1 overflow-x-auto border-b border-zinc-800">
          {tabs.map((item) => {
            const Icon = item.icon;
            const activeTab = tab === item.id;
            return (
              <button
                key={item.id}
                type="button"
                onClick={() => setTab(item.id)}
                className={`relative flex h-10 shrink-0 items-center gap-1.5 px-2 text-xs font-medium transition-colors ${
                  activeTab ? "text-zinc-100" : "text-zinc-500 hover:text-zinc-300"
                }`}
              >
                <Icon className="size-3.5" aria-hidden="true" />
                {item.label}
                {activeTab ? <span className="absolute inset-x-2 -bottom-px h-px bg-indigo-400" aria-hidden="true" /> : null}
              </button>
            );
          })}
        </div>

        {tab === "deployments" ? (
          <div className="space-y-4">
          <ProjectMetrics projectId={project.id} refreshKey={deployments.length} />
          <section className="overflow-hidden rounded-lg border border-zinc-800 bg-[#111113]">
            <header className="flex flex-wrap items-center justify-between gap-3 border-b border-zinc-800 px-4 py-3">
              <div>
                <div className="text-sm font-semibold text-zinc-100">Deployments</div>
                <div className="mt-0.5 text-xs text-zinc-500">Every release attempt, newest first.</div>
              </div>
              <Button
                variant="ghost"
                icon={<RefreshCw className="size-3.5" aria-hidden="true" />}
                onClick={() => reload().catch((err) => setError(errorMessage(err)))}
              >
                Refresh
              </Button>
            </header>
            {deployments.length === 0 ? (
              <div className="p-4">
                <EmptyState title="No deployments" description="Deploy the project to create the first candidate container." />
              </div>
            ) : (
              <div>
                <div className="hidden grid-cols-[8.5rem_minmax(0,1.2fr)_minmax(0,1fr)_5rem_auto] gap-3 border-b border-zinc-800 px-4 py-2 text-[10px] font-medium uppercase tracking-wide text-zinc-500 xl:grid">
                  <span>State</span>
                  <span>Commit</span>
                  <span>Image</span>
                  <span>Duration</span>
                  <span className="text-right">Actions</span>
                </div>
                {deployments.map((deployment) => (
                  <div
                    key={deployment.id}
                    className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1.5 border-b border-zinc-800/80 px-4 py-3 last:border-b-0 xl:grid-cols-[8.5rem_minmax(0,1.2fr)_minmax(0,1fr)_5rem_auto] xl:items-center xl:gap-3"
                  >
                    <div className="col-start-1 row-start-1" title={deployment.error || undefined}>
                      <StatusLabel status={deployment.status} />
                    </div>
                    <div className="col-start-2 row-start-1 min-w-0 xl:col-start-2">
                      <div className="font-mono text-xs tabular-nums text-zinc-300">{shortCommit(deployment.commit_sha)}</div>
                      <div className="mt-0.5 text-[11px] tabular-nums text-zinc-500">
                        {deploymentTrigger(deployment)}
                        <span className="mx-1 text-zinc-800">/</span>
                        {relativeTime(deployment.created_at)}
                      </div>
                      {deploymentFailure(deployment) ? (
                        <div className="mt-0.5 text-[11px] text-red-400/90" title={deployment.error}>
                          {deploymentFailure(deployment)}
                        </div>
                      ) : null}
                    </div>
                    <div className="hidden min-w-0 truncate text-[11px] text-zinc-500 xl:col-start-3 xl:row-start-1 xl:block" title={deployment.image_ref}>
                      {shortImage(deployment.image_ref)}
                    </div>
                    <div className="hidden text-[11px] tabular-nums text-zinc-500 xl:col-start-4 xl:row-start-1 xl:block">
                      {formatDuration(deployment.created_at, deployment.updated_at)}
                    </div>
                    <div className="col-span-2 col-start-1 row-start-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-[11px] tabular-nums text-zinc-500 xl:hidden">
                      <span>{formatDuration(deployment.created_at, deployment.updated_at)}</span>
                      <span className="min-w-0 truncate" title={deployment.image_ref}>{shortImage(deployment.image_ref)}</span>
                    </div>
                    <div className="col-span-2 col-start-1 row-start-3 flex items-center justify-end gap-1 xl:col-span-1 xl:col-start-5 xl:row-start-1">
                      <Button
                        variant="ghost"
                        className="h-8 px-2"
                        icon={<Terminal className="size-3.5" aria-hidden="true" />}
                        onClick={() => {
                          setSelectedDeploymentId(deployment.id);
                          setTab("logs");
                        }}
                      >
                        View Logs
                      </Button>
                      <Button
                        variant="danger-ghost"
                        className="h-8 px-2"
                        icon={<RotateCcw className="size-3.5" aria-hidden="true" />}
                        disabled={!deployment.image_ref || busy === `rollback-${deployment.id}`}
                        onClick={() => rollback(deployment)}
                      >
                        Rollback
                      </Button>
                    </div>
                  </div>
                ))}
              </div>
            )}
          </section>
          </div>
        ) : null}

        {tab === "logs" ? (
          <section className="space-y-3">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <div>
                <div className="text-sm font-semibold text-zinc-100">Live logs</div>
                <div className="mt-0.5 text-xs text-zinc-500">Streamed over SSE with persisted replay and secret redaction.</div>
              </div>
              {deployments.length > 0 ? (
                <Select
                  value={selectedDeployment?.id || ""}
                  onChange={(event) => setSelectedDeploymentId(event.target.value)}
                  className="w-full sm:w-72"
                >
                  {deployments.map((deployment) => (
                    <option key={deployment.id} value={deployment.id}>
                      {deployment.status} / {shortCommit(deployment.commit_sha)} / {relativeTime(deployment.created_at)}
                    </option>
                  ))}
                </Select>
              ) : null}
            </div>
            {selectedDeployment ? (
              <LogPanel deployment={selectedDeployment} />
            ) : (
              <EmptyState title="No logs yet" description="Deploy the project to start streaming build and deployment output." />
            )}
          </section>
        ) : null}

        {tab === "environment" ? (
          <section className="overflow-hidden rounded-lg border border-zinc-800 bg-[#111113]">
            <header className="border-b border-zinc-800 px-4 py-3">
              <div className="text-sm font-semibold text-zinc-100">Environment variables</div>
              <div className="mt-0.5 text-xs text-zinc-500">
                Values are encrypted at rest and never returned by the API. Logs redact every known value.
              </div>
            </header>
            <div className="border-b border-zinc-800 bg-zinc-900/20 p-4">
              <div className="grid gap-3 md:grid-cols-[1fr_1fr_auto_auto] md:items-end">
                <Field label="Key">
                  <TextInput
                    value={envName}
                    onChange={(event) => setEnvName(event.target.value.toUpperCase())}
                    placeholder="DATABASE_URL"
                    className="font-mono"
                  />
                </Field>
                <Field label="Value">
                  <TextInput
                    type="password"
                    value={envValue}
                    onChange={(event) => setEnvValue(event.target.value)}
                    placeholder="Value"
                    className="font-mono"
                  />
                </Field>
                <label className="flex h-10 cursor-pointer items-center gap-2 text-xs text-zinc-400">
                  <input
                    type="checkbox"
                    checked={envBuild}
                    onChange={(event) => setEnvBuild(event.target.checked)}
                    className="size-4 rounded border-zinc-700 bg-zinc-900 accent-orange-500"
                  />
                  Build time
                </label>
                <Button
                  variant="create"
                  icon={<Plus className="size-4" aria-hidden="true" />}
                  onClick={saveEnv}
                  disabled={busy === "env"}
                >
                  Add Variable
                </Button>
              </div>
            </div>
            {envKeys.length === 0 ? (
              <div className="px-4 py-10 text-center text-sm text-zinc-500">No environment variables.</div>
            ) : (
              <div>
                <div className="hidden grid-cols-[1fr_1fr_auto] gap-3 border-b border-zinc-800 px-4 py-2 text-[10px] font-medium uppercase tracking-wide text-zinc-500 sm:grid">
                  <span>Key</span>
                  <span>Masked Value</span>
                  <span className="text-right">Actions</span>
                </div>
                {envKeys.map((item) => (
                  <div
                    key={item.key}
                    className="grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-3 gap-y-1 border-b border-zinc-800/80 px-4 py-3 last:border-b-0 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto]"
                  >
                    <span className="col-start-1 row-start-1 truncate font-mono text-xs text-zinc-300">{item.key}</span>
                    <span className="col-span-2 col-start-1 row-start-2 flex items-center gap-2 text-xs text-zinc-500 sm:col-span-1 sm:col-start-2 sm:row-start-1">
                      <span className="font-mono">••••••••</span>
                      <span className="rounded border border-zinc-800 bg-zinc-900 px-1.5 py-0.5 text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                        {item.build_time ? "build" : "runtime"}
                      </span>
                    </span>
                    <Button
                      variant="danger-ghost"
                      className="col-start-2 row-start-1 ml-auto h-8 w-8 px-0 sm:col-start-3"
                      icon={<Trash2 className="size-3.5" aria-hidden="true" />}
                      onClick={() => deleteEnv(item.key)}
                      disabled={busy === `env-${item.key}`}
                      aria-label={`Delete ${item.key}`}
                    />
                  </div>
                ))}
              </div>
            )}
          </section>
        ) : null}

        {tab === "domains" ? (
          <div className="space-y-4">
            <div className="grid items-start gap-4 lg:grid-cols-2">
              <Panel title="Domain" description="Caddy routes this hostname to the active candidate and manages TLS.">
                <Field label="Route host" hint="Point an A or AAAA record at this server before deploying.">
                  <TextInput
                    value={form.host}
                    onChange={(event) => setForm({ ...form, host: event.target.value })}
                    placeholder="app.example.com"
                  />
                </Field>
                <div className="mt-4 rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2 text-[11px] text-zinc-500">
                  {project.route?.host ? `https://${project.route.host}` : "No domain configured"}
                </div>
              </Panel>
              <Panel
                title="Remote CI workflow"
                description="Copy this file to .github/workflows/drydock-deploy.yml for GitHub Actions builds."
                actions={
                  project.build.mode === "remote" ? (
                    <>
                      <Button
                        variant="ghost"
                        className="h-8 px-2"
                        icon={workflowCopied ? <Check className="size-3.5 text-emerald-400" aria-hidden="true" /> : <Copy className="size-3.5" aria-hidden="true" />}
                        onClick={copyWorkflow}
                        disabled={!workflow}
                      >
                        {workflowCopied ? "Copied" : "Copy"}
                      </Button>
                      <Button
                        variant="ghost"
                        className="h-8 px-2"
                        icon={<Download className="size-3.5" aria-hidden="true" />}
                        onClick={() =>
                          download(`/api/projects/${id}/workflow`, `${project.slug}-drydock-deploy.yml`).catch((err) =>
                            setError(errorMessage(err)),
                          )
                        }
                      >
                        Download
                      </Button>
                    </>
                  ) : undefined
                }
              >
                {workflowLoading ? (
                  <Spinner label="Loading workflow" />
                ) : workflowError ? (
                  <ErrorNote>{workflowError}</ErrorNote>
                ) : project.build.mode === "remote" ? (
                  <div className="overflow-hidden rounded-md border border-zinc-800">
                    <div className="flex items-center gap-2 border-b border-zinc-800 bg-zinc-900/50 px-3 py-2">
                      <Workflow className="size-3.5 text-zinc-500" aria-hidden="true" />
                      <span className="truncate font-mono text-[10px] text-zinc-500">
                        .github/workflows/drydock-deploy.yml
                      </span>
                    </div>
                    <pre className="log-scroll max-h-72 overflow-auto bg-[#050506] p-3 font-mono text-[11px] leading-5 text-zinc-400">
                      {workflow}
                    </pre>
                  </div>
                ) : (
                  <div className="rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-4 text-xs leading-5 text-zinc-500">
                    Switch to remote CI build in Build & Health to generate the GitHub Actions workflow.
                  </div>
                )}
              </Panel>
            </div>
            <Panel
              title="Domain check"
              description="Compare DNS answers with this host, probe ports 80 and 443, and inspect the live certificate."
              actions={
                <Button
                  variant="neutral"
                  icon={<Globe2 className="size-3.5" aria-hidden="true" />}
                  onClick={checkDomain}
                  disabled={domainBusy || !form.host.trim()}
                >
                  {domainBusy ? "Checking" : "Run check"}
                </Button>
              }
            >
              <div className="mb-4">
                <Field
                  label="Expected IP addresses"
                  hint="Optional, comma separated. Defaults to this host's non-loopback interface addresses."
                >
                  <TextInput
                    value={expectedIPs}
                    onChange={(event) => setExpectedIPs(event.target.value)}
                    placeholder="203.0.113.10, 2001:db8::10"
                    className="font-mono"
                  />
                </Field>
              </div>
              {domainReport ? (
                <div className="space-y-3 text-xs">
                  <div
                    className={`rounded-md border px-3 py-2 ${
                      domainReport.ok
                        ? "border-emerald-500/20 bg-emerald-500/10 text-emerald-300"
                        : "border-orange-500/20 bg-orange-500/10 text-orange-300"
                    }`}
                  >
                    {domainReport.ok ? "All checks passed." : "One or more checks need attention."}
                  </div>
                  <dl className="grid gap-2 sm:grid-cols-2">
                    <div className="rounded-md border border-zinc-800 bg-zinc-900/40 p-3">
                      <dt className="text-zinc-500">DNS</dt>
                      <dd className="mt-1 text-zinc-300">
                        A {(domainReport.dns.a || []).join(", ") || "none"}
                      </dd>
                      <dd className="text-zinc-300">
                        AAAA {(domainReport.dns.aaaa || []).join(", ") || "none"}
                      </dd>
                      <dd className={domainReport.dns.matches ? "text-emerald-400" : "text-orange-400"}>
                        {domainReport.dns.matches ? "Matches this host" : "Does not match expected addresses"}
                      </dd>
                      {domainReport.dns.error ? <dd className="text-red-400">{domainReport.dns.error}</dd> : null}
                    </div>
                    <div className="rounded-md border border-zinc-800 bg-zinc-900/40 p-3">
                      <dt className="text-zinc-500">Ports</dt>
                      {(domainReport.ports || []).map((port) => (
                        <dd key={port.port} className={port.open ? "text-emerald-400" : "text-red-400"}>
                          {port.port}: {port.open ? "open" : "closed"}
                        </dd>
                      ))}
                    </div>
                    <div className="rounded-md border border-zinc-800 bg-zinc-900/40 p-3">
                      <dt className="text-zinc-500">Caddy</dt>
                      <dd className={domainReport.caddy.reachable ? "text-emerald-400" : "text-red-400"}>
                        {!domainReport.caddy.checked
                          ? "Not checked"
                          : domainReport.caddy.reachable
                            ? "Admin API reachable"
                            : domainReport.caddy.error || "Unreachable"}
                      </dd>
                    </div>
                    <div className="rounded-md border border-zinc-800 bg-zinc-900/40 p-3">
                      <dt className="text-zinc-500">TLS</dt>
                      <dd className={domainReport.tls.ready ? "text-emerald-400" : "text-red-400"}>
                        {domainReport.tls.ready ? "Certificate presented" : domainReport.tls.error || "Not ready"}
                      </dd>
                      {domainReport.tls.ready ? (
                        <>
                          <dd className="mt-1 break-words text-zinc-400">Issuer: {domainReport.tls.issuer || "unknown"}</dd>
                          <dd className="break-words text-zinc-400">Subject: {domainReport.tls.subject || "unknown"}</dd>
                          <dd className="text-zinc-400">
                            Expires in {domainReport.tls.days_remaining ?? "?"} days
                          </dd>
                        </>
                      ) : null}
                    </div>
                  </dl>
                </div>
              ) : (
                <div className="text-xs leading-5 text-zinc-500">
                  Run a check after the DNS record points at this server. The report is read-only and does not change Caddy.
                </div>
              )}
            </Panel>
            <div className="flex justify-end">{saveButton}</div>
          </div>
        ) : null}

        {tab === "build" ? (
          <div className="space-y-4">
            <Panel
              title="Source"
              description="Build from a Git repository or deploy a prebuilt OCI image through the same readiness-gated release path."
            >
              <div className="grid gap-4 lg:grid-cols-3">
                <Field label="Source type">
                  <Select
                    value={form.sourceType}
                    onChange={(event) =>
                      setForm({ ...form, sourceType: event.target.value as ConfigForm["sourceType"] })
                    }
                  >
                    <option value="git">Git repository</option>
                    <option value="image">Prebuilt OCI image</option>
                  </Select>
                </Field>
                {form.sourceType === "image" ? (
                  <>
                    <Field label="Image reference" hint="For example ghcr.io/owner/app:latest or registry.example.com/app:1.4.">
                      <TextInput
                        value={form.imageRef}
                        onChange={(event) => setForm({ ...form, imageRef: event.target.value })}
                        placeholder="ghcr.io/owner/app:latest"
                        className="font-mono"
                      />
                    </Field>
                    <Field label="Registry credential" hint="Optional. Configure registries in Settings.">
                      <Select
                        value={form.registryId}
                        onChange={(event) => setForm({ ...form, registryId: event.target.value })}
                      >
                        <option value="">None</option>
                        {registries.map((registry) => (
                          <option key={registry.id} value={registry.id}>
                            {registry.name} ({registry.host})
                          </option>
                        ))}
                      </Select>
                    </Field>
                  </>
                ) : (
                  <div className="lg:col-span-2">
                    <div className="rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-3 text-xs leading-5 text-zinc-500">
                      {project.repo_full_name
                        ? `Building from ${project.repo_full_name} on branch ${project.branch}.`
                        : "No repository is connected. Import a repository from the GitHub App page or switch to a prebuilt image."}
                    </div>
                  </div>
                )}
              </div>
              {form.sourceType === "image" ? (
                <div className="mt-4 flex justify-end">
                  <Button
                    variant="update"
                    icon={<Play className="size-4" aria-hidden="true" />}
                    onClick={deployImage}
                    disabled={busy === "deploy-image" || !form.imageRef.trim()}
                  >
                    {busy === "deploy-image" ? "Deploying" : "Deploy image"}
                  </Button>
                </div>
              ) : null}
            </Panel>
            <div className="grid items-start gap-4 lg:grid-cols-2">
              <Panel title="Build" description="Dockerfile builds run through BuildKit. Railpack handles zero-config detection.">
                <div className="space-y-4">
                  <Field label="Build mode">
                    <Select value={form.mode} onChange={(event) => setForm({ ...form, mode: event.target.value })}>
                      <option value="remote">Remote CI build</option>
                      <option value="local">Local build</option>
                    </Select>
                  </Field>
                  <Field label="Dockerfile path" hint="Used when the repository contains this file.">
                    <TextInput
                      value={form.dockerfilePath}
                      onChange={(event) => setForm({ ...form, dockerfilePath: event.target.value })}
                      className="font-mono"
                    />
                  </Field>
                  <Field label="Install command" hint="Passed as RAILPACK_INSTALL_CMD.">
                    <TextInput
                      value={form.installCmd}
                      onChange={(event) => setForm({ ...form, installCmd: event.target.value })}
                      className="font-mono"
                      placeholder="npm ci"
                    />
                  </Field>
                  <Field label="Build command" hint="Passed as --build-cmd.">
                    <TextInput
                      value={form.buildCmd}
                      onChange={(event) => setForm({ ...form, buildCmd: event.target.value })}
                      className="font-mono"
                      placeholder="npm run build"
                    />
                  </Field>
                  <Field label="Start command" hint="Passed as --start-cmd.">
                    <TextInput
                      value={form.startCmd}
                      onChange={(event) => setForm({ ...form, startCmd: event.target.value })}
                      className="font-mono"
                      placeholder="node server.js"
                    />
                  </Field>
                  <Field label="Static output directory" hint="Sets RAILPACK_SPA_OUTPUT_DIR.">
                    <TextInput
                      value={form.outputDir}
                      onChange={(event) => setForm({ ...form, outputDir: event.target.value })}
                      className="font-mono"
                      placeholder="dist"
                    />
                  </Field>
                  <Field label="Build memory limit" hint="MB. 0 uses the instance default. MemorySwap is pinned to the same value.">
                    <TextInput
                      type="number"
                      min={0}
                      value={form.buildMemoryMB}
                      onChange={(event) => setForm({ ...form, buildMemoryMB: Number(event.target.value) })}
                      className="tabular-nums"
                    />
                  </Field>
                </div>
              </Panel>
              <Panel title="Health and resources" description="The candidate becomes active only after the readiness probe succeeds.">
                <div className="space-y-4">
                  <Field label="Container port">
                    <TextInput
                      type="number"
                      min={1}
                      max={65535}
                      value={form.containerPort}
                      onChange={(event) => setForm({ ...form, containerPort: Number(event.target.value) })}
                      className="tabular-nums"
                    />
                  </Field>
                  <Field label="Health path" hint="HTTP 200 on this path. Use tcp for a TCP dial check.">
                    <TextInput
                      value={form.healthPath}
                      onChange={(event) => setForm({ ...form, healthPath: event.target.value })}
                    />
                  </Field>
                  <Field label="Memory limit" hint={`Currently ${formatBytes(form.memoryMB * 1024 * 1024)}.`}>
                    <TextInput
                      type="number"
                      min={16}
                      value={form.memoryMB}
                      onChange={(event) => setForm({ ...form, memoryMB: Number(event.target.value) })}
                      className="tabular-nums"
                    />
                  </Field>
                  <Field label="CPU limit" hint="Cores assigned as NanoCPUs.">
                    <TextInput
                      type="number"
                      min={0.1}
                      step={0.1}
                      value={form.cpu}
                      onChange={(event) => setForm({ ...form, cpu: Number(event.target.value) })}
                      className="tabular-nums"
                    />
                  </Field>
                  <Field label="PIDs limit" hint="0 leaves the Docker default. Set a cap to stop process floods.">
                    <TextInput
                      type="number"
                      min={0}
                      value={form.pidsLimit}
                      onChange={(event) => setForm({ ...form, pidsLimit: Number(event.target.value) })}
                      className="tabular-nums"
                    />
                  </Field>
                  <label className="flex cursor-pointer items-center gap-2 text-xs text-zinc-400">
                    <input
                      type="checkbox"
                      checked={form.autoDeploy}
                      onChange={(event) => setForm({ ...form, autoDeploy: event.target.checked })}
                      className="size-4 rounded border-zinc-700 bg-zinc-900 accent-emerald-500"
                    />
                    Deploy automatically on matching branch pushes
                  </label>
                </div>
              </Panel>
            </div>
            <div className="grid items-start gap-4 lg:grid-cols-2">
              <Panel
                title="Push webhook"
                description="Optional per-app HMAC secret and branch filter for GitHub push events."
              >
                <div className="space-y-4">
                  <Field label="Branch filter" hint="Only pushes to this branch deploy. Defaults to the project branch.">
                    <TextInput
                      value={form.webhookBranch}
                      onChange={(event) => setForm({ ...form, webhookBranch: event.target.value })}
                      placeholder={project.branch}
                    />
                  </Field>
                  <Field
                    label="Webhook secret"
                    hint={
                      project.webhook_enabled
                        ? "A secret is configured. Leave blank to keep it, or enter a new value to rotate."
                        : "Stored encrypted with AES-256-GCM. Leave blank to keep push webhooks disabled."
                    }
                  >
                    <TextInput
                      type="password"
                      value={form.webhookSecret}
                      onChange={(event) => setForm({ ...form, webhookSecret: event.target.value })}
                      placeholder={project.webhook_enabled ? "Configured" : "Optional HMAC secret"}
                    />
                  </Field>
                  <div className="text-xs text-zinc-500">
                    Signature header: <span className="font-mono text-zinc-400">X-Hub-Signature-256</span>
                  </div>
                </div>
              </Panel>
            </div>
            <div className="flex justify-end">{saveButton}</div>

            <section className="rounded-lg border border-red-500/20 bg-red-500/[0.04] p-5">
              <div className="text-sm font-semibold text-red-300">Delete project</div>
              <p className="mt-1 max-w-2xl text-xs leading-5 text-zinc-500">
                Removes the project record and Caddy route. Active containers are stopped. Images remain for the garbage collector.
              </p>
              <Button
                variant="danger"
                className="mt-4"
                icon={<Trash2 className="size-4" aria-hidden="true" />}
                onClick={removeProject}
                disabled={busy === "delete"}
              >
                {busy === "delete" ? "Deleting" : "Delete Project"}
              </Button>
            </section>
          </div>
        ) : null}
      </div>
    </>
  );
}
