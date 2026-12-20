import { useEffect, useState, type ReactNode } from "react";
import { Link, useLocation } from "react-router-dom";
import { Boxes, Database, FileInput, Github, LayoutTemplate, LogOut, Menu, Server, Settings, X } from "lucide-react";
import { api } from "../lib/api";
import type { User } from "../types";
import { LogoWithText } from "./Logo";

const navItems = [
  { to: "/projects", label: "Projects", icon: Boxes },
  { to: "/templates", label: "Templates", icon: LayoutTemplate },
  { to: "/services", label: "Services", icon: Server },
  { to: "/import", label: "Import Compose", icon: FileInput },
  { to: "/github", label: "GitHub App", icon: Github },
  { to: "/system", label: "System & GC", icon: Database },
  { to: "/settings", label: "Settings", icon: Settings },
];

type Health = {
  status: string;
  version: string;
  database: string;
};

export function AppShell({ user, onLogout, children }: { user: User; onLogout: () => void; children: ReactNode }) {
  const location = useLocation();
  const [open, setOpen] = useState(false);
  const [health, setHealth] = useState<Health | null>(null);

  useEffect(() => {
    let live = true;
    const load = () => {
      api<Health>("/healthz")
        .then((value) => {
          if (live) setHealth(value);
        })
        .catch(() => {
          if (live) setHealth(null);
        });
    };
    load();
    const timer = window.setInterval(load, 30000);
    return () => {
      live = false;
      window.clearInterval(timer);
    };
  }, []);

  useEffect(() => {
    if (!open) return;
    const previous = document.body.style.overflow;
    document.body.style.overflow = "hidden";
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") setOpen(false);
    };
    window.addEventListener("keydown", onKey);
    return () => {
      document.body.style.overflow = previous;
      window.removeEventListener("keydown", onKey);
    };
  }, [open]);

  const online = health?.status === "ok";

  const sidebar = (
    <div className="flex h-full flex-col bg-[#111113]">
      <div className="flex h-16 items-center justify-between border-b border-zinc-800 px-5">
        <LogoWithText />
        <button
          type="button"
          onClick={() => setOpen(false)}
          className="grid size-8 place-items-center rounded-md text-zinc-500 hover:bg-zinc-900 hover:text-zinc-200 md:hidden"
          aria-label="Close navigation"
        >
          <X className="size-4" aria-hidden="true" />
        </button>
      </div>

      <nav className="flex-1 space-y-1 overflow-y-auto px-3 py-4" aria-label="Main navigation">
        {navItems.map((item) => {
          const Icon = item.icon;
          const active =
            item.to === "/projects"
              ? location.pathname === "/projects" || location.pathname.startsWith("/projects/")
              : location.pathname === item.to || location.pathname.startsWith(`${item.to}/`);
          return (
            <Link
              key={item.to}
              to={item.to}
              onClick={() => setOpen(false)}
              aria-current={active ? "page" : undefined}
              className={`flex h-9 items-center gap-2.5 rounded-md px-2.5 text-[13px] font-medium transition-colors ${
                active
                  ? "bg-zinc-900 text-zinc-50"
                  : "text-zinc-400 hover:bg-zinc-900/60 hover:text-zinc-200"
              }`}
            >
              <Icon className={`size-4 ${active ? "text-indigo-400" : "text-zinc-500"}`} aria-hidden="true" />
              <span className="flex-1">{item.label}</span>
              {active ? <span className="h-4 w-px bg-indigo-500/70" aria-hidden="true" /> : null}
            </Link>
          );
        })}
      </nav>

      <div className="border-t border-zinc-800 p-3">
        <div className="flex items-center justify-between rounded-md px-2 py-2">
          <span className="text-[11px] font-medium text-zinc-400">{online ? "Daemon online" : "Daemon offline"}</span>
          <span className="text-[10px] tabular-nums text-zinc-500">
            {health?.version || "unknown"}
          </span>
        </div>
        <div className="mt-1 flex items-center justify-between gap-2 rounded-md px-2 py-2">
          <div className="min-w-0">
            <div className="truncate text-[12px] font-medium text-zinc-300">{user.name || user.email}</div>
            <div className="truncate text-[10px] text-zinc-500">{user.role}</div>
          </div>
          <button
            type="button"
            onClick={onLogout}
            className="grid size-8 shrink-0 place-items-center rounded-md text-zinc-500 transition-colors hover:bg-zinc-900 hover:text-zinc-200"
            aria-label="Sign out"
            title="Sign out"
          >
            <LogOut className="size-4" aria-hidden="true" />
          </button>
        </div>
      </div>
    </div>
  );

  return (
    <div className="min-h-screen bg-zinc-950 text-zinc-100">
      <aside className="fixed inset-y-0 left-0 z-50 hidden w-60 border-r border-zinc-800 md:block">{sidebar}</aside>

      {open ? (
        <button
          type="button"
          className="fixed inset-0 z-40 bg-black/70 md:hidden"
          onClick={() => setOpen(false)}
          aria-label="Close navigation overlay"
        />
      ) : null}
      <aside
        aria-hidden={!open}
        inert={!open}
        className={`fixed inset-y-0 left-0 z-50 w-60 border-r border-zinc-800 bg-[#111113] shadow-2xl shadow-black transition-transform duration-200 md:hidden ${
          open ? "translate-x-0" : "-translate-x-full"
        }`}
      >
        {sidebar}
      </aside>

      <div className="min-h-screen md:pl-60">
        <header className="sticky top-0 z-30 flex h-14 items-center justify-between border-b border-zinc-800 bg-zinc-950/90 px-4 backdrop-blur md:hidden">
          <LogoWithText />
          <button
            type="button"
            onClick={() => setOpen(true)}
            className="grid size-9 place-items-center rounded-md border border-zinc-800 text-zinc-400 hover:bg-zinc-900 hover:text-zinc-100"
            aria-label="Open navigation"
          >
            <Menu className="size-4" aria-hidden="true" />
          </button>
        </header>
        <main className="mx-auto w-full max-w-6xl px-4 py-6 sm:px-6 md:py-8">{children}</main>
      </div>
    </div>
  );
}
