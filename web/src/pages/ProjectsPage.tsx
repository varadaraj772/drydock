import { useEffect, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { ChevronRight, FolderGit2, GitBranch, Globe2, Plus } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import { relativeTime, shortCommit } from "../lib/format";
import type { Project } from "../types";
import { Button, EmptyState, ErrorNote, PageHeader, Spinner, StatusLabel } from "../components/ui";

export function ProjectsPage() {
  const navigate = useNavigate();
  const [projects, setProjects] = useState<Project[]>([]);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  useEffect(() => {
    let live = true;
    api<{ projects: Project[] | null }>("/api/projects")
      .then((data) => {
        if (live) setProjects(data.projects || []);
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

  return (
    <>
      <PageHeader
        title="Projects"
        description="Applications running on this host, each with an isolated network and a Caddy route."
        actions={
          <Button
            variant="create"
            icon={<Plus className="size-4" aria-hidden="true" />}
            onClick={() => navigate("/github")}
          >
            Import repository
          </Button>
        }
      />

      {error ? <div className="mb-5"><ErrorNote>{error}</ErrorNote></div> : null}

      {loading ? (
        <Spinner label="Loading projects" />
      ) : projects.length === 0 ? (
        <EmptyState
          title="No projects yet"
          description="Connect a GitHub App, choose a repository and Drydock will detect how to build it."
          action={
            <Button
              variant="create"
              icon={<Plus className="size-4" aria-hidden="true" />}
              onClick={() => navigate("/github")}
            >
              Import repository
            </Button>
          }
        />
      ) : (
        <>
          <div className="mb-4 flex items-center justify-between">
            <span className="text-xs text-zinc-500">
              {projects.length} {projects.length === 1 ? "project" : "projects"}
            </span>
            <a href="/healthz" target="_blank" rel="noreferrer" className="text-xs text-zinc-500 hover:text-zinc-300">
              Host health
            </a>
          </div>
          <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-3">
            {projects.map((project) => {
              const deployment = project.active_deployment;
              return (
                <article
                  key={project.id}
                  className="group flex min-h-[190px] flex-col rounded-lg border border-zinc-800 bg-[#111113] p-5 transition-colors hover:border-zinc-700"
                >
                  <div className="flex items-start justify-between gap-3">
                    <div className="min-w-0">
                      <Link
                        to={`/projects/${project.id}`}
                        className="truncate text-sm font-semibold text-zinc-100 transition-colors hover:text-white"
                      >
                        {project.name}
                      </Link>
                      <div className="mt-1 flex items-center gap-1.5 truncate text-xs text-zinc-500">
                        <FolderGit2 className="size-3.5 shrink-0" aria-hidden="true" />
                        <span className="truncate">{project.repo_full_name || "Manual image deployment"}</span>
                      </div>
                    </div>
                    <StatusLabel status={deployment?.status} />
                  </div>

                  <div className="mt-4 flex flex-wrap items-center gap-2">
                    <span className="inline-flex items-center gap-1 rounded border border-zinc-800 bg-zinc-900 px-2 py-0.5 text-xs font-medium text-zinc-400">
                      <GitBranch className="size-3" aria-hidden="true" />
                      {project.branch}
                    </span>
                    {project.route?.host ? (
                      <a
                        href={`https://${project.route.host}`}
                        target="_blank"
                        rel="noreferrer"
                        className="inline-flex min-w-0 items-center gap-1 text-xs text-zinc-400 transition-colors hover:text-indigo-300"
                        title={`Open ${project.route.host}`}
                      >
                        <Globe2 className="size-3 shrink-0" aria-hidden="true" />
                        <span className="truncate">{project.route.host}</span>
                      </a>
                    ) : (
                      <span className="text-xs text-zinc-500">No domain</span>
                    )}
                  </div>

                  <div className="mt-auto flex items-center justify-between gap-3 border-t border-zinc-800/80 pt-4">
                    <div className="min-w-0 text-[11px] tabular-nums text-zinc-500">
                      {deployment ? (
                        <span>
                          <span className="font-mono">{shortCommit(deployment.commit_sha)}</span>
                          <span className="mx-1.5 text-zinc-800">/</span>
                          {relativeTime(deployment.created_at)}
                        </span>
                      ) : (
                        <span>No deployments</span>
                      )}
                    </div>
                    <Link
                      to={`/projects/${project.id}`}
                      className="inline-flex items-center gap-1 text-xs font-medium text-zinc-500 transition-colors group-hover:text-zinc-200"
                    >
                      View
                      <ChevronRight className="size-3.5" aria-hidden="true" />
                    </Link>
                  </div>
                </article>
              );
            })}
          </div>
        </>
      )}
    </>
  );
}
