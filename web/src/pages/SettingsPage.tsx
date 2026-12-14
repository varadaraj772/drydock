import { useCallback, useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { Bell, KeyRound, LogOut, Plus, Send, Trash2 } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { NotificationTarget, Registry, SystemInfo, User } from "../types";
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

const emptyRegistry = { name: "", host: "", username: "", password: "" };
const emptyNotification = { name: "", kind: "generic", url: "", chat_id: "", enabled: true };

export function SettingsPage({ user, onLogout }: { user: User; onLogout: () => void }) {
  const [info, setInfo] = useState<SystemInfo | null>(null);
  const [registries, setRegistries] = useState<Registry[]>([]);
  const [notifications, setNotifications] = useState<NotificationTarget[]>([]);
  const [registryForm, setRegistryForm] = useState(emptyRegistry);
  const [notificationForm, setNotificationForm] = useState(emptyNotification);
  const [loading, setLoading] = useState(true);
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const [notice, setNotice] = useState("");

  const loadExtras = useCallback(async () => {
    if (user.role !== "admin") return;
    const [registryData, notificationData] = await Promise.all([
      api<{ registries: Registry[] | null }>("/api/registries"),
      api<{ notifications: NotificationTarget[] | null }>("/api/notifications"),
    ]);
    setRegistries(registryData.registries || []);
    setNotifications(notificationData.notifications || []);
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
          </>
        ) : null}
      </div>
    </>
  );
}
