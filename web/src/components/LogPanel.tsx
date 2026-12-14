import { useEffect, useRef, useState } from "react";
import { ArrowDownToLine, Check, Copy, Search, Terminal } from "lucide-react";
import type { Deployment, LogEntry } from "../types";
import { shortCommit } from "../lib/format";

type LevelFilter = "ALL" | "ERROR" | "WARN";

function logLevel(entry: LogEntry): "ERROR" | "WARN" | "INFO" {
  if (entry.stream === "stderr" || /\b(error|fatal|panic|fail(?:ed)?)\b/i.test(entry.line)) return "ERROR";
  if (/\bwarn(?:ing)?\b/i.test(entry.line)) return "WARN";
  return "INFO";
}

function renderLine(line: string) {
  return line.split(/(\[REDACTED\])/g).map((part, index) =>
    part === "[REDACTED]" ? (
      <mark
        key={index}
        className="rounded bg-amber-500/15 px-0.5 font-medium text-amber-300"
      >
        {part}
      </mark>
    ) : (
      <span key={index}>{part}</span>
    ),
  );
}

export function LogPanel({ deployment }: { deployment: Deployment }) {
  const [logs, setLogs] = useState<LogEntry[]>([]);
  const [state, setState] = useState<"connecting" | "open" | "reconnecting">("connecting");
  const [error, setError] = useState("");
  const [autoScroll, setAutoScroll] = useState(true);
  const [copied, setCopied] = useState(false);
  const [query, setQuery] = useState("");
  const [level, setLevel] = useState<LevelFilter>("ALL");
  const scrollRef = useRef<HTMLDivElement>(null);
  const seen = useRef(new Set<number>());

  useEffect(() => {
    setLogs([]);
    seen.current = new Set();
    setState("connecting");
    setError("");
    const source = new EventSource(`/api/deployments/${deployment.id}/logs/stream`);

    source.onopen = () => {
      setState("open");
      setError("");
    };
    source.onmessage = (event) => {
      try {
        const entry = JSON.parse(event.data) as LogEntry;
        if (seen.current.has(entry.seq)) return;
        seen.current.add(entry.seq);
        setLogs((current) => [...current.slice(-4000), entry]);
      } catch {
        setError("Received an unreadable log line.");
      }
    };
    source.onerror = () => {
      setState("reconnecting");
    };
    return () => source.close();
  }, [deployment.id]);

  const visibleLogs = logs.filter((entry) => {
    if (query.trim() && !entry.line.toLowerCase().includes(query.trim().toLowerCase())) return false;
    const entryLevel = logLevel(entry);
    if (level === "ERROR") return entryLevel === "ERROR";
    if (level === "WARN") return entryLevel === "WARN" || entryLevel === "ERROR";
    return true;
  });
  const filterKey = `${level}:${query}`;

  useEffect(() => {
    const container = scrollRef.current;
    if (autoScroll && container) container.scrollTop = container.scrollHeight;
  }, [logs, autoScroll, filterKey]);

  async function copyLogs() {
    try {
      await navigator.clipboard.writeText(visibleLogs.map((entry) => entry.line).join("\n"));
      setCopied(true);
      window.setTimeout(() => setCopied(false), 1600);
    } catch {
      setError("Could not copy logs to the clipboard.");
    }
  }

  const stateLabel = state === "open" ? "Live" : state === "reconnecting" ? "Reconnecting" : "Connecting";
  const stateColor =
    state === "open" ? "text-emerald-300" : state === "reconnecting" ? "text-orange-300" : "text-zinc-500";

  return (
    <div className="overflow-hidden rounded-lg border border-zinc-800">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-zinc-800 bg-[#111113] px-3 py-2">
        <div className="flex min-w-0 items-center gap-2">
          <Terminal className="size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
          <span className="truncate text-xs font-medium text-zinc-300">Deployment log</span>
          <span className="font-mono text-[10px] tabular-nums text-zinc-500">{shortCommit(deployment.commit_sha)}</span>
          <span role="status" aria-live="polite" className={`text-[10px] font-medium ${stateColor}`}>
            {stateLabel}
          </span>
        </div>
        <div className="flex items-center gap-1">
          <button
            type="button"
            onClick={() => setAutoScroll((value) => !value)}
            aria-pressed={autoScroll}
            className={`inline-flex h-7 items-center gap-1.5 rounded px-2 text-[10px] font-medium transition-colors ${
              autoScroll ? "bg-zinc-800 text-zinc-200" : "text-zinc-500 hover:bg-zinc-900 hover:text-zinc-300"
            }`}
            title="Toggle auto-scroll"
          >
            <ArrowDownToLine className="size-3" aria-hidden="true" />
            Auto-scroll
          </button>
          <button
            type="button"
            onClick={copyLogs}
            className="inline-flex h-7 items-center gap-1.5 rounded px-2 text-[10px] font-medium text-zinc-500 transition-colors hover:bg-zinc-900 hover:text-zinc-200"
            title="Copy logs"
          >
            {copied ? <Check className="size-3 text-emerald-400" aria-hidden="true" /> : <Copy className="size-3" aria-hidden="true" />}
            {copied ? "Copied" : "Copy"}
          </button>
        </div>
      </div>

      <div className="flex flex-wrap items-center gap-2 border-b border-zinc-800 bg-[#111113] px-3 py-2">
        <label className="flex h-7 min-w-0 flex-1 items-center gap-2 rounded border border-zinc-800 bg-[#18181B] px-2 sm:max-w-64">
          <Search className="size-3.5 shrink-0 text-zinc-500" aria-hidden="true" />
          <input
            value={query}
            onChange={(event) => setQuery(event.target.value)}
            placeholder="Search logs"
            className="min-w-0 flex-1 border-0 bg-transparent text-xs text-zinc-200 outline-none placeholder:text-zinc-500"
          />
        </label>
        <select
          value={level}
          onChange={(event) => setLevel(event.target.value as LevelFilter)}
          className="h-7 rounded border border-zinc-800 bg-[#18181B] px-2 text-[10px] font-medium text-zinc-300 outline-none"
          aria-label="Log level filter"
        >
          <option value="ALL">ALL</option>
          <option value="ERROR">ERROR</option>
          <option value="WARN">WARN</option>
        </select>
        <span className="text-[10px] tabular-nums text-zinc-500">
          {visibleLogs.length} of {logs.length}
        </span>
      </div>

      {error ? (
        <div role="alert" className="border-b border-red-500/20 bg-red-500/10 px-3 py-2 text-xs text-red-300">
          {error}
        </div>
      ) : null}
      {state === "reconnecting" ? (
        <div role="status" className="border-b border-orange-500/20 bg-orange-500/10 px-3 py-2 text-xs text-orange-300">
          Connection lost. Reconnecting automatically.
        </div>
      ) : null}

      <div ref={scrollRef} className="log-scroll h-[calc(100vh-22rem)] min-h-[26rem] overflow-y-auto bg-[#050506] p-4 font-mono text-xs leading-6">
        {visibleLogs.length === 0 ? (
          <div className="text-zinc-500">
            {logs.length === 0
              ? state === "connecting"
                ? "Connecting to the log stream."
                : "No log lines yet."
              : "No log lines match the current filter."}
          </div>
        ) : (
          visibleLogs.map((entry) => (
            <div key={entry.seq} className="grid grid-cols-[3.25rem_1fr] gap-3 py-px">
              <span className="select-none text-right tabular-nums text-zinc-700">{entry.seq}</span>
              <span className={entry.stream === "stderr" ? "whitespace-pre-wrap break-all text-red-300" : "whitespace-pre-wrap break-all text-zinc-300"}>
                {renderLine(entry.line)}
              </span>
            </div>
          ))
        )}
      </div>
    </div>
  );
}
