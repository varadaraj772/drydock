import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { Archive, Bell, KeyRound, LogOut, Play, Plus, Send, Trash2 } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import { formatBytes, formatDate } from "../lib/format";
import type { BackupsResponse, NotificationTarget, Registry, SystemInfo, User } from "../types";
import {
  Button,
  ErrorNote,
  Field,
  Notice,
  PageHeader,
  Panel,
  Select,
  Spinner,
  TextInput,
} from "../components/ui";

function accountInitials(user: User) {
  const source = user.name?.trim() || user.email;
  const parts = source.split(/[\s@._-]+/).filter(Boolean);
  return parts.slice(0, 2).map((part) => part.charAt(0).toUpperCase()).join("") || "?";
}

type BackupForm = {
  enabled: boolean;
  interval: string;
  dir: string;
  retention: number;
  includeServices: boolean;
};

const emptyRegistry = { name: "", host: "", username: "", password: "" };
const emptyNotification = { name: "", kind: "generic", url: "", chat_id: "", enabled: true };
const emptyBackupForm: BackupForm = {
  enabled: false,
  interval: "24h",
  dir: "",
  retention: 7,
  includeServices: true,
};

export function SettingsPage({ user, onLogout }: { user: User; onLogout: () => void }) {
  const [info, setInfo] = useState<SystemInfo | null>(null);
  const [registries, setRegistries] = useState<Registry[]>([]);
  const [notifications, setNotifications] = useState<NotificationTarget[]>([]);
  const [backups, setBackups] = useState<BackupsResponse | null>(null);
  const [registryForm, setRegistryForm] = useState(emptyRegistry);
  const [notificationForm, setNotificationForm] = useState(emptyNotification);
  const [backupForm, setBackupForm] = useState<BackupForm>(emptyBackupForm);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const loadExtras = useCallback(async () => {
    if (user.role !== "admin") return;
    const [registryData, notificationData, backupData] = await Promise.all([
      api<{ registries: Registry[] | null }>("/api/registries"),
      api<{ notifications: NotificationTarget[] | null }>("/api/notifications"),
      api<BackupsResponse>("/api/backups"),
    ]);
    setRegistries(registryData.registries || []);
    setNotifications(notificationData.notifications || []);
    setBackups(backupData);
    const config = backupData.config;
    setBackupForm({
      enabled: Boolean(config.backup_enabled),
      interval: config.backup_interval || "24h",
      dir: config.backup_dir || "",
      retention: config.backup_retention_count || 7,
      includeServices: Boolean(config.backup_include_services),
    });
  }, [user.role]);

  useEffect(() => {
    let live = true;
    Promise.all([api<SystemInfo>("/api/system/info"), loadExtras()])
      .then(([system]) => {
        if (live) setInfo(system);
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
  }, [loadExtras]);

  async function logout() {
    try {
      await api("/api/auth/logout", { method: "POST" });
    } finally {
      onLogout();
    }
  }

  async function createRegistry() {
    setBusy("registry");
    setError("");
    setNotice("");
    try {
      await api("/api/registries", {
        method: "POST",
        body: JSON.stringify(registryForm),
      });
      setRegistryForm(emptyRegistry);
      setNotice("Registry credential saved. The password is encrypted and never returned.");
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function deleteRegistry(registry: Registry) {
    if (!window.confirm(`Delete registry ${registry.name}? Projects using it lose the credential.`)) return;
    setBusy(`registry-${registry.id}`);
    setError("");
    try {
      await api(`/api/registries/${registry.id}`, { method: "DELETE" });
      setNotice(`${registry.name} deleted.`);
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function createNotification() {
    setBusy("notification");
    setError("");
    setNotice("");
    try {
      await api("/api/notifications", {
        method: "POST",
        body: JSON.stringify(notificationForm),
      });
      setNotificationForm(emptyNotification);
      setNotice("Notification target saved. The webhook URL is encrypted at rest.");
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function toggleNotification(target: NotificationTarget) {
    setBusy(`notification-${target.id}`);
    setError("");
    try {
      await api(`/api/notifications/${target.id}`, {
        method: "PATCH",
        body: JSON.stringify({ enabled: !target.enabled }),
      });
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function testNotification(target: NotificationTarget) {
    setBusy(`test-${target.id}`);
    setError("");
    setNotice("");
    try {
      await api(`/api/notifications/${target.id}/test`, { method: "POST" });
      setNotice(`Test notification sent to ${target.name}.`);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function deleteNotification(target: NotificationTarget) {
    if (!window.confirm(`Delete notification target ${target.name}?`)) return;
    setBusy(`notification-${target.id}`);
    setError("");
    try {
      await api(`/api/notifications/${target.id}`, { method: "DELETE" });
      setNotice(`${target.name} deleted.`);
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function saveBackupSchedule() {
    setBusy("backup-save");
    setError("");
    setNotice("");
    try {
      await api("/api/backups/config", {
        method: "PUT",
        body: JSON.stringify({
          backup_enabled: backupForm.enabled,
          backup_interval: backupForm.interval,
          backup_dir: backupForm.dir,
          backup_retention_count: Math.round(Number(backupForm.retention)),
          backup_include_services: backupForm.includeServices,
        }),
      });
      setNotice("Backup schedule saved.");
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  async function runBackupNow() {
    setBusy("backup-run");
    setError("");
    setNotice("");
    try {
      await api("/api/backups/run", { method: "POST" });
      setNotice("Backup completed and retention pruning ran.");
      await loadExtras();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy("");
    }
  }

  if (loading) return <Spinner label="Loading settings" />;

  return (
    <>
      <PageHeader title="Settings" description="Account, instance details, registry credentials and deployment notifications." />
      <div className="space-y-6">
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        {notice ? <Notice>{notice}</Notice> : null}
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

        {user.role === "admin" ? (
          <>
            <Panel
              title="Registry credentials"
              description="Encrypted credentials for authenticated image pulls. Passwords are never returned by the API."
            >
              <div className="grid gap-3 md:grid-cols-4">
                <Field label="Name">
                  <TextInput
                    value={registryForm.name}
                    onChange={(event) => setRegistryForm({ ...registryForm, name: event.target.value })}
                    placeholder="ghcr"
                  />
                </Field>
                <Field label="Host">
                  <TextInput
                    value={registryForm.host}
                    onChange={(event) => setRegistryForm({ ...registryForm, host: event.target.value })}
                    placeholder="ghcr.io"
                    className="font-mono"
                  />
                </Field>
                <Field label="Username">
                  <TextInput
                    value={registryForm.username}
                    onChange={(event) => setRegistryForm({ ...registryForm, username: event.target.value })}
                    placeholder="owner"
                  />
                </Field>
                <Field label="Password or token">
                  <TextInput
                    type="password"
                    value={registryForm.password}
                    onChange={(event) => setRegistryForm({ ...registryForm, password: event.target.value })}
                    placeholder="Token"
                  />
                </Field>
              </div>
              <div className="mt-4 flex justify-end">
                <Button
                  variant="create"
                  icon={<Plus className="size-4" aria-hidden="true" />}
                  onClick={createRegistry}
                  disabled={busy === "registry" || !registryForm.name || !registryForm.host || !registryForm.password}
                >
                  {busy === "registry" ? "Saving" : "Add registry"}
                </Button>
              </div>
              <div className="mt-4 space-y-2">
                {registries.length === 0 ? (
                  <div className="rounded-md border border-dashed border-zinc-800 px-3 py-6 text-center text-xs text-zinc-500">
                    No registry credentials.
                  </div>
                ) : (
                  registries.map((registry) => (
                    <div
                      key={registry.id}
                      className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2.5"
                    >
                      <div className="flex min-w-0 items-center gap-2">
                        <KeyRound className="size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
                        <span className="truncate text-xs font-medium text-zinc-200">{registry.name}</span>
                        <span className="truncate font-mono text-[11px] text-zinc-500">{registry.host}</span>
                        {registry.username ? (
                          <span className="text-[11px] text-zinc-500">{registry.username}</span>
                        ) : null}
                      </div>
                      <Button
                        variant="danger-ghost"
                        className="h-8 px-2"
                        icon={<Trash2 className="size-3.5" aria-hidden="true" />}
                        onClick={() => deleteRegistry(registry)}
                        disabled={busy === `registry-${registry.id}`}
                      >
                        Delete
                      </Button>
                    </div>
                  ))
                )}
              </div>
            </Panel>

            <Panel
              title="Deployment notifications"
              description="Bounded outbound webhooks for deploy.succeeded, deploy.failed and deploy.rolled_back."
            >
              <div className="grid gap-3 md:grid-cols-5">
                <Field label="Name">
                  <TextInput
                    value={notificationForm.name}
                    onChange={(event) => setNotificationForm({ ...notificationForm, name: event.target.value })}
                    placeholder="ops-alerts"
                  />
                </Field>
                <Field label="Kind">
                  <Select
                    value={notificationForm.kind}
                    onChange={(event) => setNotificationForm({ ...notificationForm, kind: event.target.value })}
                  >
                    <option value="generic">Generic JSON</option>
                    <option value="discord">Discord</option>
                    <option value="slack">Slack</option>
                    <option value="telegram">Telegram</option>
                  </Select>
                </Field>
                <Field label="Webhook URL" hint="Encrypted at rest.">
                  <TextInput
                    type="password"
                    value={notificationForm.url}
                    onChange={(event) => setNotificationForm({ ...notificationForm, url: event.target.value })}
                    placeholder="https://..."
                    className="font-mono"
                  />
                </Field>
                <Field label="Chat ID" hint="Telegram only.">
                  <TextInput
                    value={notificationForm.chat_id}
                    onChange={(event) => setNotificationForm({ ...notificationForm, chat_id: event.target.value })}
                    placeholder="Optional"
                    className="font-mono"
                  />
                </Field>
                <div className="flex items-end">
                  <Button
                    variant="create"
                    className="w-full"
                    icon={<Bell className="size-4" aria-hidden="true" />}
                    onClick={createNotification}
                    disabled={
                      busy === "notification" ||
                      !notificationForm.name ||
                      !notificationForm.url ||
                      (notificationForm.kind === "telegram" && !notificationForm.chat_id)
                    }
                  >
                    {busy === "notification" ? "Saving" : "Add target"}
                  </Button>
                </div>
              </div>
              <div className="mt-4 space-y-2">
                {notifications.length === 0 ? (
                  <div className="rounded-md border border-dashed border-zinc-800 px-3 py-6 text-center text-xs text-zinc-500">
                    No notification targets.
                  </div>
                ) : (
                  notifications.map((target) => (
                    <div
                      key={target.id}
                      className="flex flex-wrap items-center justify-between gap-3 rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2.5"
                    >
                      <div className="flex min-w-0 flex-wrap items-center gap-2">
                        <span className="truncate text-xs font-medium text-zinc-200">{target.name}</span>
                        <span className="rounded border border-zinc-800 bg-zinc-900 px-1.5 py-0.5 text-[10px] font-medium uppercase tracking-wide text-zinc-500">
                          {target.kind}
                        </span>
                        <span className={target.enabled ? "text-[11px] text-emerald-400" : "text-[11px] text-zinc-500"}>
                          {target.enabled ? "enabled" : "disabled"}
                        </span>
                      </div>
                      <div className="flex flex-wrap items-center gap-1">
                        <Button
                          variant="ghost"
                          className="h-8 px-2"
                          icon={<Send className="size-3.5" aria-hidden="true" />}
                          onClick={() => testNotification(target)}
                          disabled={busy === `test-${target.id}`}
                        >
                          Test
                        </Button>
                        <Button
                          variant="neutral"
                          className="h-8 px-2"
                          onClick={() => toggleNotification(target)}
                          disabled={busy === `notification-${target.id}`}
                        >
                          {target.enabled ? "Disable" : "Enable"}
                        </Button>
                        <Button
                          variant="danger-ghost"
                          className="h-8 px-2"
                          icon={<Trash2 className="size-3.5" aria-hidden="true" />}
                          onClick={() => deleteNotification(target)}
                          disabled={busy === `notification-${target.id}`}
                        >
                          Delete
                        </Button>
                      </div>
                    </div>
                  ))
                )}
              </div>
            </Panel>

            <Panel
              title="Backup schedule and retention"
              description="Scheduled SQLite snapshots use VACUUM INTO plus PRAGMA integrity_check. Native database dumps are kept in the same timestamped set when enabled."
            >
              <div className="grid gap-4 md:grid-cols-4">
                <Field label="Interval" hint="@hourly, @daily, @weekly or a duration such as 6h or 24h.">
                  <TextInput
                    value={backupForm.interval}
                    onChange={(event) => setBackupForm({ ...backupForm, interval: event.target.value })}
                    placeholder="24h"
                    className="font-mono"
                  />
                </Field>
                <div className="md:col-span-2">
                  <Field label="Backup directory" hint="Timestamped snapshot sets are written here.">
                    <TextInput
                      value={backupForm.dir}
                      onChange={(event) => setBackupForm({ ...backupForm, dir: event.target.value })}
                      placeholder="/var/lib/drydock/backups"
                      className="font-mono"
                    />
                  </Field>
                </div>
                <Field label="Retention count" hint="Keep the newest N backup sets.">
                  <TextInput
                    type="number"
                    min={1}
                    max={365}
                    value={backupForm.retention}
                    onChange={(event) => setBackupForm({ ...backupForm, retention: Number(event.target.value) })}
                    className="tabular-nums"
                  />
                </Field>
              </div>
              <div className="mt-4 flex flex-wrap items-center gap-x-6 gap-y-2">
                <label className="flex cursor-pointer items-center gap-2 text-xs text-zinc-400">
                  <input
                    type="checkbox"
                    checked={backupForm.enabled}
                    onChange={(event) => setBackupForm({ ...backupForm, enabled: event.target.checked })}
                    className="size-4 rounded border-zinc-700 bg-zinc-900 accent-emerald-500"
                  />
                  Run scheduled backups
                </label>
                <label className="flex cursor-pointer items-center gap-2 text-xs text-zinc-400">
                  <input
                    type="checkbox"
                    checked={backupForm.includeServices}
                    onChange={(event) => setBackupForm({ ...backupForm, includeServices: event.target.checked })}
                    className="size-4 rounded border-zinc-700 bg-zinc-900 accent-emerald-500"
                  />
                  Include native database add-on dumps
                </label>
              </div>
              <div className="mt-4 flex flex-wrap justify-end gap-2">
                <Button
                  variant="create"
                  icon={<Play className="size-4" aria-hidden="true" />}
                  onClick={runBackupNow}
                  disabled={busy === "backup-run"}
                >
                  {busy === "backup-run" ? "Running" : "Run backup now"}
                </Button>
                <Button variant="update" onClick={saveBackupSchedule} disabled={busy === "backup-save"}>
                  {busy === "backup-save" ? "Saving" : "Save schedule"}
                </Button>
              </div>
              <div className="mt-5 rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2.5 text-xs">
                {backups?.config.last_status ? (
                  <div
                    className={
                      backups.config.last_status === "success"
                        ? "text-emerald-300"
                        : backups.config.last_status === "failed"
                          ? "text-red-300"
                          : "text-zinc-400"
                    }
                  >
                    Last backup: {backups.config.last_status}
                    {backups.config.last_run_at ? ` at ${formatDate(backups.config.last_run_at)}` : ""}
                    {backups.config.last_error ? ` (${backups.config.last_error})` : ""}
                  </div>
                ) : (
                  <div className="text-zinc-500">No backup run recorded yet.</div>
                )}
              </div>
              <div className="mt-4">
                <div className="mb-2 flex items-center gap-2 text-xs font-medium text-zinc-300">
                  <Archive className="size-3.5 text-zinc-500" aria-hidden="true" />
                  Recent snapshots
                </div>
                {(backups?.snapshots || []).length === 0 ? (
                  <div className="rounded-md border border-dashed border-zinc-800 px-3 py-5 text-center text-xs text-zinc-500">
                    No scheduled backup files in the backup directory.
                  </div>
                ) : (
                  <div className="space-y-1.5">
                    {(backups?.snapshots || []).slice(0, 12).map((snapshot) => (
                      <div
                        key={snapshot.name}
                        className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2 text-xs"
                      >
                        <div className="flex min-w-0 items-center gap-2">
                          <span className="truncate font-mono text-zinc-300">{snapshot.name}</span>
                          <span className="text-zinc-500">{snapshot.service || "SQLite"}</span>
                        </div>
                        <div className="flex items-center gap-3 tabular-nums text-zinc-500">
                          <span>{formatBytes(snapshot.size)}</span>
                          <span>{formatDate(snapshot.timestamp)}</span>
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            </Panel>
          </>
        ) : null}
      </div>
    </>
  );
}
