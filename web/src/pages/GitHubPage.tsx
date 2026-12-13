import { useEffect, useState } from "react";
import { useNavigate } from "react-router-dom";
import {
  ArrowRight,
  Check,
  ChevronDown,
  GitBranch,
  Github,
  Globe2,
  Lock,
  Plus,
  RefreshCw,
  FolderGit2,
  Search,
} from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { GitHubInstallation, GitHubRepo, GitHubStatus } from "../types";
import { Button, ErrorNote, Field, Notice, PageHeader, Panel, Select, Spinner, TextInput } from "../components/ui";

type ManifestResponse = {
  action: string;
  state: string;
  manifest: Record<string, unknown>;
};

export function GitHubPage() {
  const navigate = useNavigate();
  const query = new URLSearchParams(window.location.search);
  const [status, setStatus] = useState<GitHubStatus | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");
  const [notice, setNotice] = useState(
    query.get("connected") ? "GitHub App connected. Install it on an account, then load installations." : "",
  );
  const [busy, setBusy] = useState("");
  const [installations, setInstallations] = useState<GitHubInstallation[]>([]);
  const [activeInstallation, setActiveInstallation] = useState<GitHubInstallation | null>(null);
  const [repos, setRepos] = useState<GitHubRepo[]>([]);
  const [search, setSearch] = useState("");
  const [activeRepo, setActiveRepo] = useState<GitHubRepo | null>(null);
  const [branches, setBranches] = useState<string[]>([]);
  const [importForm, setImportForm] = useState({
    name: "",
    slug: "",
    host: "",
    branch: "main",
    mode: "remote",
    port: 3000,
    health: "/",
  });
  const [manual, setManual] = useState({
    name: "",
    repoFullName: "",
    repoUrl: "",
    branch: "main",
    host: "",
    mode: "local",
  });

  useEffect(() => {
    const connectError = query.get("error");
    if (connectError) setError(connectError);
    loadStatus();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  async function loadStatus() {
    setLoading(true);
    try {
      const data = await api<GitHubStatus>("/api/github/status");
      setStatus(data);
      setInstallations(data.installations || []);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setLoading(false);
    }
  }

  async function connectApp() {
    setBusy("connect");
    setError("");
    try {
      const data = await api<ManifestResponse>("/api/github/manifest");
      const form = document.createElement("form");
      form.method = "POST";
      form.action = `${data.action}?state=${encodeURIComponent(data.state)}`;
      const input = document.createElement("input");
      input.type = "hidden";
      input.name = "manifest";
      input.value = JSON.stringify(data.manifest);
      form.appendChild(input);
      document.body.appendChild(form);
      form.submit();
    } catch (err) {
      setError(errorMessage(err));
      setBusy("");
    }
  }

  async function loadInstallations() {
    setBusy("installations");
    setError("");
    try {
      const data = await api<{ installations: GitHubInstallation[] | null }>("/api/github/installations");
      setInstallations(data.installations || []);
      setNotice("Installations refreshed.");
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function loadRepos(installation: GitHubInstallation) {
    setBusy(`repos-${installation.id}`);
    setError("");
    setActiveInstallation(installation);
    setActiveRepo(null);
    setRepos([]);
    setBranches([]);
    try {
      const data = await api<{ repositories: GitHubRepo[] | null }>(`/api/github/installations/${installation.id}/repos`);
      setRepos(data.repositories || []);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function chooseRepo(repo: GitHubRepo) {
    if (!activeInstallation) return;
    setActiveRepo(repo);
    setBranches([]);
    setImportForm((current) => ({
      ...current,
      name: repo.name,
      slug: repo.name.toLowerCase().replace(/[^a-z0-9]+/g, "-").replace(/^-|-$/g, ""),
      branch: repo.default_branch || "main",
    }));
    const [owner, name] = repo.full_name.split("/");
    try {
      const data = await api<{ branches: string[] | null }>(
        `/api/github/installations/${activeInstallation.id}/repos/${encodeURIComponent(owner)}/${encodeURIComponent(name)}/branches`,
      );
      setBranches(data.branches || []);
    } catch (err) {
      setError(errorMessage(err));
    }
  }

  async function importProject() {
    if (!activeRepo || !activeInstallation) return;
    if (!importForm.host.trim()) {
      setError("Route host is required.");
      return;
    }
    setBusy("import");
    setError("");
    try {
      const data = await api<{ project: { id: string } }>("/api/projects", {
        method: "POST",
        body: JSON.stringify({
          name: importForm.name,
          slug: importForm.slug,
          repo_full_name: activeRepo.full_name,
          repo_url: activeRepo.clone_url,
          branch: importForm.branch,
          installation_id: activeInstallation.id,
          host: importForm.host,
          build_mode: importForm.mode,
          health_path: importForm.health,
          container_port: Number(importForm.port),
          dockerfile_path: "Dockerfile",
        }),
      });
      navigate(`/projects/${data.project.id}`);
    } catch (err) {
      setError(errorMessage(err));
      setBusy("");
    }
  }

  async function createManual() {
    if (!manual.name.trim() || !manual.host.trim()) {
      setError("Project name and route host are required.");
      return;
    }
    setBusy("manual");
    setError("");
    try {
      const data = await api<{ project: { id: string } }>("/api/projects", {
        method: "POST",
        body: JSON.stringify({
          name: manual.name,
          repo_full_name: manual.repoFullName,
          repo_url: manual.repoUrl,
          branch: manual.branch,
          host: manual.host,
          build_mode: manual.mode,
          health_path: "/",
          container_port: 3000,
        }),
      });
      navigate(`/projects/${data.project.id}`);
    } catch (err) {
      setError(errorMessage(err));
      setBusy("");
    }
  }

  const installURL = status?.slug ? `https://github.com/apps/${status.slug}/installations/new` : "";
  const filtered = repos.filter((repo) => repo.full_name.toLowerCase().includes(search.toLowerCase()));

  if (loading) return <Spinner label="Checking GitHub connection" />;

  return (
    <>
      <PageHeader
        title="GitHub App"
        description="Connect one GitHub App, install it on an account and import repositories. Drydock creates the webhook and deploy flow for you."
        actions={
          status?.connected ? (
            <Button
              icon={<RefreshCw className="size-4" aria-hidden="true" />}
              onClick={loadInstallations}
              disabled={busy === "installations"}
            >
              Refresh installations
            </Button>
          ) : undefined
        }
      />

      {error ? <div className="mb-5"><ErrorNote>{error}</ErrorNote></div> : null}
      {notice ? <div className="mb-5"><Notice>{notice}</Notice></div> : null}

      <div className="grid gap-6 lg:grid-cols-[0.9fr_1.5fr]">
        <div className="space-y-6">
          <Panel title="Connection">
            <ol className="space-y-5">
              <li className="flex gap-3">
                <span className="mt-0.5 grid size-7 shrink-0 place-items-center rounded-md border border-zinc-800 bg-zinc-900 text-[10px] tabular-nums text-zinc-500">01</span>
                <div>
                  <div className="flex items-center gap-2 text-sm font-semibold">
                    {status?.connected ? <Check className="size-4 text-action" aria-hidden="true" /> : null}
                    Create the GitHub App
                  </div>
                  <p className="mt-1 text-sm leading-6 text-muted">
                    GitHub opens a prefilled manifest. Review it and create the app on your account.
                  </p>
                  {status?.connected ? (
                    <div className="mt-2 flex flex-wrap items-center gap-3 text-[12px] text-zinc-400">
                      <span>{status.slug || `App ${status.app_id}`}</span>
                      {status.slug ? (
                        <a
                          href={`https://github.com/settings/apps/${status.slug}`}
                          target="_blank"
                          rel="noreferrer"
                          className="text-indigo-400 hover:text-indigo-300"
                        >
                          App settings
                        </a>
                      ) : null}
                    </div>
                  ) : (
                    <Button className="mt-3" variant="create" onClick={connectApp}>
                      Start manifest flow
                    </Button>
                  )}
                </div>
              </li>
              <li className="flex gap-3">
                <span className="mt-0.5 grid size-7 shrink-0 place-items-center rounded-md border border-zinc-800 bg-zinc-900 text-[10px] tabular-nums text-zinc-500">02</span>
                <div>
                  <div className="text-sm font-semibold">Install the app</div>
                  <p className="mt-1 text-sm leading-6 text-muted">Grant access to the repositories you want Drydock to deploy.</p>
                  {installURL ? (
                    <a
                      href={installURL}
                      target="_blank"
                      rel="noreferrer"
                      className="mt-3 inline-flex h-9 items-center gap-2 rounded-md border border-zinc-800 bg-[#18181B] px-3 text-[13px] font-medium text-zinc-200 transition-colors hover:border-zinc-700 hover:bg-zinc-800"
                    >
                      <Globe2 className="size-4" aria-hidden="true" />
                      Open installation page
                    </a>
                  ) : (
                    <p className="mt-2 text-xs text-muted">Available after the app is created.</p>
                  )}
                </div>
              </li>
              <li className="flex gap-3">
                <span className="mt-0.5 grid size-7 shrink-0 place-items-center rounded-md border border-zinc-800 bg-zinc-900 text-[10px] tabular-nums text-zinc-500">03</span>
                <div>
                  <div className="text-sm font-semibold">Load installations</div>
                  <p className="mt-1 text-sm leading-6 text-muted">Drydock asks GitHub for installation tokens when browsing repositories.</p>
                  <Button
                    className="mt-3"
                    icon={<RefreshCw className="size-4" aria-hidden="true" />}
                    onClick={loadInstallations}
                    disabled={!status?.connected || busy === "installations"}
                  >
                    Load installations
                  </Button>
                </div>
              </li>
            </ol>
          </Panel>

          <Panel title="Installations" description="Accounts and organizations that granted the app access.">
            {installations.length === 0 ? (
              <p className="text-sm text-muted">No installations loaded yet.</p>
            ) : (
              <div className="overflow-hidden rounded-md border border-zinc-800">
                {installations.map((installation) => (
                  <button
                    key={installation.id}
                    type="button"
                    onClick={() => loadRepos(installation)}
                    className={`flex w-full items-center justify-between gap-3 border-b border-zinc-800 px-3 py-3 text-left transition-colors last:border-b-0 hover:bg-zinc-900/60 ${
                      activeInstallation?.id === installation.id ? "bg-zinc-900/80" : ""
                    }`}
                  >
                    <span className="flex min-w-0 items-center gap-2">
                      <Github className="size-4 shrink-0 text-zinc-500" aria-hidden="true" />
                      <span className="truncate text-sm font-medium text-zinc-200">{installation.account_login}</span>
                      <span className="text-[10px] font-medium uppercase tracking-wide text-zinc-500">{installation.account_type}</span>
                    </span>
                    <ArrowRight className="size-4 shrink-0 text-muted" aria-hidden="true" />
                  </button>
                ))}
              </div>
            )}
          </Panel>
        </div>

        <div className="space-y-6">
          <Panel
            title={activeInstallation ? `Repositories in ${activeInstallation.account_login}` : "Repositories"}
            description={activeInstallation ? "Select a repository, then choose a branch and route." : "Choose an installation to browse repositories."}
            actions={
              activeInstallation ? (
                <label className="flex h-8 items-center gap-2 rounded-md border border-zinc-800 bg-[#18181B] px-2">
                  <Search className="size-3.5 text-zinc-500" aria-hidden="true" />
                  <input
                    value={search}
                    onChange={(event) => setSearch(event.target.value)}
                    placeholder="Filter repositories"
                    className="w-40 border-0 bg-transparent text-xs text-zinc-200 outline-none placeholder:text-zinc-500"
                  />
                </label>
              ) : null
            }
          >
            {busy.startsWith("repos-") ? (
              <Spinner label="Loading repositories" />
            ) : !activeInstallation ? (
              <p className="text-sm text-muted">Pick an installation from the left.</p>
            ) : filtered.length === 0 ? (
              <p className="text-sm text-muted">No repositories found.</p>
            ) : (
              <div className="log-scroll max-h-[22rem] overflow-y-auto rounded-md border border-zinc-800">
                {filtered.map((repo) => (
                  <button
                    key={repo.full_name}
                    type="button"
                    onClick={() => chooseRepo(repo)}
                    className={`flex w-full items-center justify-between gap-3 border-b border-zinc-800 px-3 py-2.5 text-left transition-colors last:border-b-0 hover:bg-zinc-900/60 ${
                      activeRepo?.full_name === repo.full_name ? "bg-zinc-900/80" : ""
                    }`}
                  >
                    <span className="flex min-w-0 items-center gap-2">
                      <FolderGit2 className="size-4 shrink-0 text-zinc-500" aria-hidden="true" />
                      <span className="truncate text-[13px] font-medium text-zinc-300">{repo.full_name}</span>
                      {repo.private ? <Lock className="size-3 shrink-0 text-zinc-500" aria-hidden="true" /> : null}
                    </span>
                    <span className="flex items-center gap-1 text-[10px] tabular-nums text-zinc-500">
                      <GitBranch className="size-3" aria-hidden="true" />
                      {repo.default_branch}
                    </span>
                  </button>
                ))}
              </div>
            )}
          </Panel>

          {activeRepo ? (
            <Panel title="Import project" description={`${activeRepo.full_name} will be created with a Caddy route and build configuration.`}>
              <div className="grid gap-4 md:grid-cols-2">
                <Field label="Project name" required>
                  <TextInput value={importForm.name} onChange={(event) => setImportForm({ ...importForm, name: event.target.value })} />
                </Field>
                <Field label="Slug" required>
                  <TextInput
                    value={importForm.slug}
                    onChange={(event) => setImportForm({ ...importForm, slug: event.target.value })}
                  />
                </Field>
                <Field label="Route host" required hint="Point this hostname at the server. Caddy obtains TLS automatically.">
                  <TextInput
                    value={importForm.host}
                    onChange={(event) => setImportForm({ ...importForm, host: event.target.value })}
                    placeholder="app.example.com"
                  />
                </Field>
                <Field label="Branch" required>
                  <Select value={importForm.branch} onChange={(event) => setImportForm({ ...importForm, branch: event.target.value })}>
                    {branches.length === 0 ? <option value={importForm.branch}>{importForm.branch}</option> : null}
                    {branches.map((branch) => (
                      <option key={branch} value={branch}>{branch}</option>
                    ))}
                  </Select>
                </Field>
                <Field label="Build mode">
                  <Select value={importForm.mode} onChange={(event) => setImportForm({ ...importForm, mode: event.target.value })}>
                    <option value="remote">Remote CI build</option>
                    <option value="local">Local build</option>
                  </Select>
                </Field>
                <Field label="Container port">
                  <TextInput
                    type="number"
                    value={importForm.port}
                    onChange={(event) => setImportForm({ ...importForm, port: Number(event.target.value) })}
                  />
                </Field>
                <Field label="Health path">
                  <TextInput
                    value={importForm.health}
                    onChange={(event) => setImportForm({ ...importForm, health: event.target.value })}
                  />
                </Field>
              </div>
              <div className="mt-5 flex flex-wrap items-center gap-2">
                <Button
                  variant="create"
                  icon={<Plus className="size-4" aria-hidden="true" />}
                  onClick={importProject}
                  disabled={busy === "import"}
                >
                  {busy === "import" ? "Creating project" : "Create project"}
                </Button>
                <Button variant="ghost" onClick={() => setActiveRepo(null)}>Cancel</Button>
              </div>
            </Panel>
          ) : null}

          <Panel title="Manual project" description="Use an existing repository URL or create a project before wiring GitHub.">
            <details className="group">
              <summary className="flex w-fit cursor-pointer list-none items-center gap-1.5 text-[13px] font-medium text-indigo-400 hover:text-indigo-300 [&::-webkit-details-marker]:hidden">
                <ChevronDown className="size-3.5 transition-transform group-open:rotate-180" aria-hidden="true" />
                Open manual form
              </summary>
              <div className="mt-4 grid gap-4 md:grid-cols-2">
                <Field label="Project name" required>
                  <TextInput value={manual.name} onChange={(event) => setManual({ ...manual, name: event.target.value })} />
                </Field>
                <Field label="Route host" required>
                  <TextInput
                    value={manual.host}
                    onChange={(event) => setManual({ ...manual, host: event.target.value })}
                    placeholder="app.example.com"
                  />
                </Field>
                <Field label="Repository full name" hint="For example acme/demo. Optional.">
                  <TextInput
                    value={manual.repoFullName}
                    onChange={(event) => setManual({ ...manual, repoFullName: event.target.value })}
                  />
                </Field>
                <Field label="Repository URL">
                  <TextInput
                    value={manual.repoUrl}
                    onChange={(event) => setManual({ ...manual, repoUrl: event.target.value })}
                    placeholder="https://github.com/acme/demo.git"
                  />
                </Field>
                <Field label="Branch">
                  <TextInput
                    value={manual.branch}
                    onChange={(event) => setManual({ ...manual, branch: event.target.value })}
                  />
                </Field>
                <Field label="Build mode">
                  <Select value={manual.mode} onChange={(event) => setManual({ ...manual, mode: event.target.value })}>
                    <option value="remote">Remote CI build</option>
                    <option value="local">Local build</option>
                  </Select>
                </Field>
              </div>
              <Button
                className="mt-4"
                variant="create"
                icon={<Plus className="size-4" aria-hidden="true" />}
                onClick={createManual}
                disabled={busy === "manual"}
              >
                Create manual project
              </Button>
            </details>
          </Panel>
        </div>
      </div>
    </>
  );
}
