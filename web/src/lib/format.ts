export function formatDate(value?: string): string {
  if (!value) return "Not yet";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "Unknown";
  return new Intl.DateTimeFormat(undefined, {
    month: "short",
    day: "numeric",
    hour: "2-digit",
    minute: "2-digit",
  }).format(date);
}

export function formatBytes(bytes: number): string {
  if (!bytes) return "0 MB";
  const mb = bytes / (1024 * 1024);
  if (mb >= 1024) return `${(mb / 1024).toFixed(1)} GB`;
  return `${Math.round(mb)} MB`;
}

export function shortCommit(commit?: string): string {
  if (!commit) return "No commit";
  return commit.slice(0, 8);
}

export function shortImage(image?: string): string {
  if (!image) return "No image";
  const parts = image.split("/");
  return parts[parts.length - 1] || image;
}

export function statusTone(status?: string): "active" | "failed" | "progress" | "idle" {
  if (!status) return "idle";
  if (status === "ACTIVE") return "active";
  if (status === "FAILED" || status === "ROLLED_BACK") return "failed";
  if (status === "SUPERSEDED" || status === "CANCELLED") return "idle";
  return "progress";
}

export function relativeTime(value?: string): string {
  if (!value) return "Not deployed";
  const date = new Date(value);
  if (Number.isNaN(date.getTime())) return "Unknown";
  const seconds = Math.round((date.getTime() - Date.now()) / 1000);
  const abs = Math.abs(seconds);
  if (abs < 30) return "Just now";
  const formatter = new Intl.RelativeTimeFormat(undefined, { numeric: "auto" });
  if (abs < 3600) return formatter.format(Math.round(seconds / 60), "minute");
  if (abs < 86400) return formatter.format(Math.round(seconds / 3600), "hour");
  if (abs < 2592000) return formatter.format(Math.round(seconds / 86400), "day");
  return formatter.format(Math.round(seconds / 2592000), "month");
}

export function deploymentFailure(deployment: {
  failure_reason?: string;
  failure_exit_code?: number;
  failure_oom_killed?: boolean;
}): string {
  if (!deployment.failure_reason) return "";
  if (deployment.failure_oom_killed) {
    return deployment.failure_exit_code
      ? `OOM killed (exit ${deployment.failure_exit_code})`
      : "OOM killed";
  }
  switch (deployment.failure_reason) {
    case "exit_code":
      return `Exited with code ${deployment.failure_exit_code ?? "unknown"}`;
    case "restart_loop":
      return "Restart loop";
    case "health_probe":
      return "Health probe failed";
    case "proxy_switch":
      return "Caddy swap failed";
    case "inspect_failed":
      return "Container inspect failed";
    case "stability_interrupted":
      return "Stability watch interrupted";
    default:
      return deployment.failure_reason.replaceAll("_", " ");
  }
}

export function formatDuration(start?: string, end?: string): string {
  if (!start || !end) return "n/a";
  const from = new Date(start).getTime();
  const to = new Date(end).getTime();
  if (Number.isNaN(from) || Number.isNaN(to)) return "n/a";
  const seconds = Math.max(0, Math.round((to - from) / 1000));
  if (seconds < 1) return "under 1s";
  if (seconds < 60) return `${seconds}s`;
  const minutes = Math.floor(seconds / 60);
  const remaining = seconds % 60;
  if (minutes < 60) return `${minutes}m ${remaining}s`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

export function deploymentTrigger(deployment: { image_ref?: string; commit_sha?: string }): string {
  if (deployment.image_ref?.startsWith("ghcr.io/")) return "CI webhook";
  if (deployment.commit_sha) return "Git push";
  return "Manual";
}
