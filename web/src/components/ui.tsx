import type {
  ButtonHTMLAttributes,
  InputHTMLAttributes,
  ReactNode,
  SelectHTMLAttributes,
  TextareaHTMLAttributes,
} from "react";
import { CircleAlert, Info, LoaderCircle } from "lucide-react";

type Variant = "create" | "update" | "danger" | "danger-ghost" | "neutral" | "ghost" | "primary";

const variants: Record<Variant, string> = {
  create: "bg-emerald-600 text-white hover:bg-emerald-500 disabled:bg-emerald-900/60 disabled:text-emerald-200/50",
  update: "bg-orange-600 text-white hover:bg-orange-500 disabled:bg-orange-900/60 disabled:text-orange-200/50",
  danger: "bg-red-600 text-white hover:bg-red-500 disabled:bg-red-900/60 disabled:text-red-200/50",
  neutral:
    "border border-zinc-800 bg-[#18181B] text-zinc-200 hover:border-zinc-700 hover:bg-zinc-800 disabled:text-zinc-500",
  ghost: "text-zinc-400 hover:bg-zinc-900 hover:text-zinc-100 disabled:text-zinc-700",
  "danger-ghost": "text-red-400 hover:bg-red-500/10 hover:text-red-300 disabled:text-red-900",
  primary: "bg-zinc-100 text-zinc-950 hover:bg-white disabled:bg-zinc-700 disabled:text-zinc-400",
};

export function Button({
  variant = "neutral",
  icon,
  className = "",
  children,
  ...props
}: ButtonHTMLAttributes<HTMLButtonElement> & { variant?: Variant; icon?: ReactNode }) {
  return (
    <button
      type="button"
      className={`inline-flex h-9 items-center justify-center gap-2 rounded-md px-3 text-[13px] font-medium transition-colors disabled:cursor-not-allowed ${variants[variant]} ${className}`}
      {...props}
    >
      {icon}
      {children}
    </button>
  );
}

export function Field({
  label,
  hint,
  children,
  required,
}: {
  label: string;
  hint?: string;
  children: ReactNode;
  required?: boolean;
}) {
  return (
    <label className="block">
      <span className="mb-1.5 block text-[13px] font-medium text-zinc-300">
        {label}
        {required ? <span className="ml-1 text-red-400">*</span> : null}
      </span>
      {children}
      {hint ? <span className="mt-1.5 block text-xs leading-5 text-zinc-500">{hint}</span> : null}
    </label>
  );
}

export function TextInput({ className = "", ...props }: InputHTMLAttributes<HTMLInputElement>) {
  return (
    <input
      className={`h-10 w-full rounded-md border border-zinc-800 bg-[#18181B] px-3 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-indigo-500/70 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 ${className}`}
      {...props}
    />
  );
}

export function Select({ className = "", children, ...props }: SelectHTMLAttributes<HTMLSelectElement>) {
  return (
    <select
      className={`h-10 w-full appearance-none rounded-md border border-zinc-800 bg-[#18181B] px-3 text-sm text-zinc-100 transition-colors focus:border-indigo-500/70 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 ${className}`}
      {...props}
    >
      {children}
    </select>
  );
}

export function TextArea({ className = "", ...props }: TextareaHTMLAttributes<HTMLTextAreaElement>) {
  return (
    <textarea
      className={`w-full rounded-md border border-zinc-800 bg-[#18181B] px-3 py-2 text-sm text-zinc-100 placeholder:text-zinc-500 transition-colors focus:border-indigo-500/70 focus:outline-none focus:ring-2 focus:ring-indigo-500/20 ${className}`}
      {...props}
    />
  );
}

export function Panel({
  title,
  description,
  actions,
  children,
  className = "",
}: {
  title?: string;
  description?: string;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <section className={`overflow-hidden rounded-lg border border-zinc-800 bg-[#111113] ${className}`}>
      {(title || actions) && (
        <header className="flex flex-wrap items-start justify-between gap-3 border-b border-zinc-800 px-5 py-4">
          <div>
            {title ? <h2 className="text-sm font-semibold text-zinc-100">{title}</h2> : null}
            {description ? <p className="mt-1 max-w-2xl text-[13px] leading-5 text-zinc-500">{description}</p> : null}
          </div>
          {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
        </header>
      )}
      <div className="p-5">{children}</div>
    </section>
  );
}

const statusClasses = {
  active: "border-emerald-500/20 bg-emerald-500/10 text-emerald-300",
  failed: "border-red-500/20 bg-red-500/10 text-red-300",
  progress: "border-orange-500/20 bg-orange-500/10 text-orange-300",
  idle: "border-zinc-800 bg-zinc-900 text-zinc-400",
};

const statusText: Record<string, string> = {
  ACTIVE: "Active",
  BUILDING: "Building",
  QUEUED: "Queued",
  FAILED: "Failed",
  ROLLED_BACK: "Rolled back",
  SUPERSEDED: "Superseded",
  CANCELLED: "Cancelled",
};

export function StatusLabel({ status, className = "" }: { status?: string; className?: string }) {
  const tone = statusTone(status);
  const label = status ? statusText[status] || status.toLowerCase().replaceAll("_", " ") : "Not deployed";
  return (
    <span
      className={`inline-flex items-center rounded border px-2 py-0.5 text-xs font-medium ${statusClasses[tone]} ${className}`}
    >
      {label}
    </span>
  );
}

function statusTone(status?: string): keyof typeof statusClasses {
  if (!status) return "idle";
  if (status === "ACTIVE") return "active";
  if (status === "FAILED" || status === "ROLLED_BACK") return "failed";
  if (status === "SUPERSEDED" || status === "CANCELLED") return "idle";
  return "progress";
}

export function PageHeader({
  title,
  description,
  actions,
}: {
  title: string;
  description?: string;
  actions?: ReactNode;
}) {
  return (
    <header className="mb-6 flex flex-wrap items-start justify-between gap-4 border-b border-zinc-800 pb-5">
      <div className="max-w-2xl">
        <h1 className="text-2xl font-semibold leading-tight tracking-tight text-zinc-50">{title}</h1>
        {description ? <p className="mt-1.5 text-sm leading-6 text-zinc-400">{description}</p> : null}
      </div>
      {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
    </header>
  );
}

export function ErrorNote({ children }: { children: ReactNode }) {
  return (
    <div
      role="alert"
      className="flex items-start gap-2 rounded-md border border-red-500/20 bg-red-500/10 px-3 py-2.5 text-[13px] text-red-300"
    >
      <CircleAlert className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
      <span>{children}</span>
    </div>
  );
}

export function Notice({ children }: { children: ReactNode }) {
  return (
    <div
      role="status"
      className="flex items-start gap-2 rounded-md border border-indigo-500/20 bg-indigo-500/10 px-3 py-2.5 text-[13px] text-indigo-200"
    >
      <Info className="mt-0.5 size-4 shrink-0" aria-hidden="true" />
      <span>{children}</span>
    </div>
  );
}

export function Spinner({ label = "Loading" }: { label?: string }) {
  return (
    <div role="status" className="flex items-center gap-2 text-sm text-zinc-500">
      <LoaderCircle className="size-4 animate-spin" aria-hidden="true" />
      <span>{label}</span>
    </div>
  );
}

export function EmptyState({
  title,
  description,
  action,
}: {
  title: string;
  description: string;
  action?: ReactNode;
}) {
  return (
    <div className="rounded-lg border border-dashed border-zinc-800 px-6 py-16 text-center">
      <h3 className="text-sm font-semibold text-zinc-200">{title}</h3>
      <p className="mx-auto mt-1.5 max-w-md text-[13px] leading-6 text-zinc-500">{description}</p>
      {action ? <div className="mt-5 flex justify-center">{action}</div> : null}
    </div>
  );
}
