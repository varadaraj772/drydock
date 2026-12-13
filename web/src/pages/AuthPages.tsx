import { useState, type FormEvent, type ReactNode } from "react";
import { Check } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import type { User } from "../types";
import { Button, ErrorNote, Field, TextInput } from "../components/ui";
import { LogoWithText } from "../components/Logo";

function AuthLayout({ children }: { children: ReactNode }) {
  return (
    <div className="relative grid min-h-screen place-items-center overflow-hidden bg-zinc-950 px-4 py-10">
      <div
        className="pointer-events-none absolute inset-x-0 top-0 h-72 bg-[radial-gradient(ellipse_at_top,rgba(99,102,241,0.12),transparent_65%)]"
        aria-hidden="true"
      />
      <div className="relative w-full max-w-md">
        <div className="mb-6 flex justify-center">
          <LogoWithText />
        </div>
        <div className="rounded-xl border border-zinc-800 bg-[#111113] p-8 shadow-2xl shadow-black/40">{children}</div>
        <p className="mt-5 text-center text-[10px] font-medium tracking-[0.12em] text-zinc-500">
          SINGLE BINARY DEPLOY CONTROL
        </p>
      </div>
    </div>
  );
}

export function SetupPage({ onDone }: { onDone: (user: User) => void }) {
  const params = new URLSearchParams(window.location.search);
  const [step, setStep] = useState<1 | 2>(1);
  const [token, setToken] = useState(params.get("token") || "");
  const [name, setName] = useState("");
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [confirm, setConfirm] = useState("");
  const [panelDomain, setPanelDomain] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  function continueToAccount() {
    if (!token.trim()) {
      setError("Enter the one-time setup token.");
      return;
    }
    setError("");
    setStep(2);
  }

  async function submit(event: FormEvent) {
    event.preventDefault();
    if (password !== confirm) {
      setError("Passwords do not match.");
      return;
    }
    setBusy(true);
    setError("");
    try {
      const result = await api<{ user: User }>("/api/setup", {
        method: "POST",
        body: JSON.stringify({
          token,
          name,
          email,
          password,
          panel_domain: panelDomain,
        }),
      });
      onDone(result.user);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <AuthLayout>
      <div className="mb-6">
        <div className="flex items-center justify-between">
          <div className="text-[15px] font-semibold text-zinc-100">Set up Drydock</div>
          <div className="text-[10px] font-medium tabular-nums tracking-wide text-zinc-500">STEP {step} OF 2</div>
        </div>
        <div className="mt-4 grid grid-cols-2 gap-2">
          {["Setup token", "Administrator"].map((label, index) => {
            const completed = index === 0 && step === 2;
            const active = step === index + 1;
            return (
              <div
                key={label}
                className={`flex items-center gap-2 rounded-md border px-2.5 py-2 text-[11px] ${
                  active
                    ? "border-indigo-500/30 bg-indigo-500/10 text-indigo-200"
                    : completed
                      ? "border-emerald-500/20 bg-emerald-500/10 text-emerald-300"
                      : "border-zinc-800 bg-zinc-900/40 text-zinc-500"
                }`}
              >
                <span className="grid size-4 place-items-center rounded border border-current/30">
                  {completed ? <Check className="size-2.5" aria-hidden="true" /> : index + 1}
                </span>
                {label}
              </div>
            );
          })}
        </div>
      </div>

      {error ? <div className="mb-5"><ErrorNote>{error}</ErrorNote></div> : null}

      {step === 1 ? (
        <div className="space-y-4">
          <div className="text-[11px] font-medium text-zinc-500">One-time bootstrap token</div>
          <Field label="Setup token" hint="Printed by the installer or available in the daemon log." required>
            <TextInput
              value={token}
              onChange={(event) => setToken(event.target.value)}
              autoComplete="one-time-code"
              autoFocus
            />
          </Field>
          <Button variant="primary" className="w-full" onClick={continueToAccount}>
            Continue
          </Button>
        </div>
      ) : (
        <form className="space-y-4" onSubmit={submit}>
          <Field label="Name">
            <TextInput value={name} onChange={(event) => setName(event.target.value)} autoComplete="name" autoFocus />
          </Field>
          <Field label="Email" required>
            <TextInput
              type="email"
              value={email}
              onChange={(event) => setEmail(event.target.value)}
              autoComplete="username"
              required
            />
          </Field>
          <Field label="Password" hint="At least 8 characters." required>
            <TextInput
              type="password"
              value={password}
              onChange={(event) => setPassword(event.target.value)}
              autoComplete="new-password"
              minLength={8}
              required
            />
          </Field>
          <Field label="Confirm password" required>
            <TextInput
              type="password"
              value={confirm}
              onChange={(event) => setConfirm(event.target.value)}
              autoComplete="new-password"
              minLength={8}
              required
            />
          </Field>
          <Field label="Panel domain" hint="Optional. Caddy will add a TLS route for this hostname.">
            <TextInput
              value={panelDomain}
              onChange={(event) => setPanelDomain(event.target.value)}
              placeholder="drydock.example.com"
            />
          </Field>
          <Button type="submit" variant="create" disabled={busy} className="w-full">
            {busy ? "Creating account" : "Create Account"}
          </Button>
          <Button
            variant="ghost"
            className="w-full"
            onClick={() => {
              setError("");
              setStep(1);
            }}
          >
            Back to token
          </Button>
        </form>
      )}
    </AuthLayout>
  );
}

export function LoginPage({ onDone }: { onDone: (user: User) => void }) {
  const [email, setEmail] = useState("");
  const [password, setPassword] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);

  async function submit(event: FormEvent) {
    event.preventDefault();
    setBusy(true);
    setError("");
    try {
      const result = await api<{ user: User }>("/api/auth/login", {
        method: "POST",
        body: JSON.stringify({ email, password }),
      });
      onDone(result.user);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  }

  return (
    <AuthLayout>
      <div className="mb-6">
        <h1 className="text-lg font-semibold tracking-tight text-zinc-100">Sign in</h1>
        <p className="mt-1 text-[13px] text-zinc-500">Use the administrator account created during setup.</p>
      </div>
      <form className="space-y-4" onSubmit={submit}>
        {error ? <ErrorNote>{error}</ErrorNote> : null}
        <Field label="Email" required>
          <TextInput
            type="email"
            value={email}
            onChange={(event) => setEmail(event.target.value)}
            autoComplete="username"
            autoFocus
            required
          />
        </Field>
        <Field label="Password" required>
          <TextInput
            type="password"
            value={password}
            onChange={(event) => setPassword(event.target.value)}
            autoComplete="current-password"
            required
          />
        </Field>
        <Button type="submit" variant="primary" disabled={busy} className="w-full">
          {busy ? "Signing in" : "Sign In"}
        </Button>
      </form>
    </AuthLayout>
  );
}
