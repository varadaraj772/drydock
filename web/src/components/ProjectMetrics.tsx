import { useCallback, useEffect, useMemo, useState } from "react";
import { Activity, RefreshCw } from "lucide-react";
import { api, errorMessage } from "../lib/api";
import { formatBytes, relativeTime } from "../lib/format";
import type { MetricPoint, ProjectMetricsReport } from "../types";
import { Button, ErrorNote, Panel, Select, Spinner } from "./ui";

type MetricWindow = "1h" | "6h" | "24h";

function eventTone(type: string): string {
  if (type === "oom_kill" || type === "exit" || type === "rollback") return "text-red-400";
  if (type === "reload") return "text-orange-400";
  if (type === "deploy") return "text-emerald-400";
  return "text-zinc-400";
}

function eventLabel(type: string): string {
  return type.replaceAll("_", " ");
}

function Sparkline({
  samples,
  events,
  from,
  to,
  value,
  label,
  unit,
  tone,
}: {
  samples: MetricPoint[];
  events: MetricPoint[];
  from: string;
  to: string;
  value: (point: MetricPoint) => number;
  label: string;
  unit: string;
  tone: string;
}) {
  const geometry = useMemo(() => {
    const width = 600;
    const height = 130;
    const padX = 8;
    const padTop = 8;
    const padBottom = 8;
    const start = new Date(from).getTime();
    const end = new Date(to).getTime();
    const span = Math.max(1, end - start);
    const values = samples.map(value);
    const max = Math.max(1, ...values);
    const xFor = (timestamp: string) => {
      const t = new Date(timestamp).getTime();
      const ratio = Math.max(0, Math.min(1, (t - start) / span));
      return padX + ratio * (width - padX * 2);
    };
    const yFor = (v: number) => padTop + (1 - Math.max(0, v) / max) * (height - padTop - padBottom);
    const points = samples.map((point, index) => {
      const x = xFor(point.timestamp);
      const y = yFor(values[index]);
      return `${x.toFixed(1)},${y.toFixed(1)}`;
    });
    return { width, height, padTop, padBottom, max, xFor, points };
  }, [samples, events, from, to, value]);

  return (
    <div>
      <div className="mb-1.5 flex items-baseline justify-between gap-2 text-[11px] text-zinc-500">
        <span>{label}</span>
        <span className="tabular-nums text-zinc-400">
          {samples.length > 0 ? `${value(samples[samples.length - 1]).toFixed(1)} ${unit}` : "No samples"}
        </span>
      </div>
      <svg
        viewBox={`0 0 ${geometry.width} ${geometry.height}`}
        className={`h-28 w-full overflow-visible ${tone}`}
        role="img"
        aria-label={`${label} timeline`}
        preserveAspectRatio="none"
      >
        <line x1="0" y1={geometry.padTop} x2={geometry.width} y2={geometry.padTop} stroke="currentColor" strokeOpacity="0.12" />
        <line
          x1="0"
          y1={geometry.height - geometry.padBottom}
          x2={geometry.width}
          y2={geometry.height - geometry.padBottom}
          stroke="currentColor"
          strokeOpacity="0.18"
        />
        {events.map((event, index) => (
          <g key={`${event.timestamp}-${event.event_type}-${index}`} className={eventTone(event.event_type)}>
            <title>{`${eventLabel(event.event_type)}${event.detail ? `: ${event.detail}` : ""}`}</title>
            <line
              x1={geometry.xFor(event.timestamp)}
              y1={geometry.padTop}
              x2={geometry.xFor(event.timestamp)}
              y2={geometry.height - geometry.padBottom}
              stroke="currentColor"
              strokeWidth="1.5"
              strokeDasharray="3 3"
              opacity="0.8"
            />
          </g>
        ))}
        {geometry.points.length > 0 ? (
          <polyline
            fill="none"
            stroke="currentColor"
            strokeWidth="1.8"
            strokeLinejoin="round"
            strokeLinecap="round"
            points={geometry.points.join(" ")}
          />
        ) : null}
      </svg>
    </div>
  );
}

export function ProjectMetrics({ projectId, refreshKey = 0 }: { projectId: string; refreshKey?: number }) {
  const [window, setWindow] = useState<MetricWindow>("1h");
  const [report, setReport] = useState<ProjectMetricsReport | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState("");

  const load = useCallback(async () => {
    setError("");
    try {
      const data = await api<ProjectMetricsReport>(`/api/projects/${projectId}/metrics?window=${window}`);
      setReport(data);
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setLoading(false);
    }
  }, [projectId, window]);

  useEffect(() => {
    let live = true;
    setLoading(true);
    api<ProjectMetricsReport>(`/api/projects/${projectId}/metrics?window=${window}`)
      .then((data) => {
        if (live) setReport(data);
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
  }, [projectId, window, refreshKey]);

  const samples = report?.samples || [];
  const events = report?.events || [];
  const recentEvents = [...events].reverse().slice(0, 6);

  return (
    <Panel
      title="Resource timeline"
      description="Bounded 24-hour samples from the daemon sampler with deploy, reload, rollback and crash markers."
      actions={
        <>
          <Select
            value={window}
            onChange={(event) => setWindow(event.target.value as MetricWindow)}
            className="h-8 w-24 text-xs"
            aria-label="Metrics window"
          >
            <option value="1h">1 hour</option>
            <option value="6h">6 hours</option>
            <option value="24h">24 hours</option>
          </Select>
          <Button
            variant="ghost"
            className="h-8 px-2"
            icon={<RefreshCw className="size-3.5" aria-hidden="true" />}
            onClick={load}
            disabled={loading}
          >
            Refresh
          </Button>
        </>
      }
    >
      {error ? <ErrorNote>{error}</ErrorNote> : null}
      {loading && !report ? (
        <Spinner label="Loading metrics" />
      ) : report ? (
        <div className="space-y-4">
          <div className="grid grid-cols-2 gap-3 text-xs sm:grid-cols-4">
            <div className="rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2">
              <div className="text-zinc-500">CPU avg / max</div>
              <div className="mt-1 tabular-nums text-zinc-200">
                {report.summary.cpu_avg.toFixed(1)}% / {report.summary.cpu_max.toFixed(1)}%
              </div>
            </div>
            <div className="rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2">
              <div className="text-zinc-500">Memory avg / max</div>
              <div className="mt-1 tabular-nums text-zinc-200">
                {report.summary.memory_avg_mb.toFixed(1)} / {report.summary.memory_max_mb.toFixed(1)} MB
              </div>
            </div>
            <div className="rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2">
              <div className="text-zinc-500">Memory limit</div>
              <div className="mt-1 tabular-nums text-zinc-200">
                {report.summary.memory_limit_mb > 0
                  ? formatBytes(report.summary.memory_limit_mb * 1024 * 1024)
                  : "Not reported"}
              </div>
            </div>
            <div className="rounded-md border border-zinc-800 bg-zinc-900/40 px-3 py-2">
              <div className="text-zinc-500">Samples / events</div>
              <div className="mt-1 tabular-nums text-zinc-200">
                {report.summary.sample_count} / {report.summary.event_count}
              </div>
            </div>
          </div>
          <div className="grid gap-5 lg:grid-cols-2">
            <Sparkline
              samples={samples}
              events={events}
              from={report.from}
              to={report.to}
              value={(point) => point.cpu_percent}
              label="CPU percent"
              unit="%"
              tone="text-indigo-400"
            />
            <Sparkline
              samples={samples}
              events={events}
              from={report.from}
              to={report.to}
              value={(point) => point.memory_rss_mb}
              label="Memory RSS"
              unit="MB"
              tone="text-emerald-400"
            />
          </div>
          {report.truncated ? (
            <div className="text-[11px] text-orange-300">Showing the newest {samples.length + events.length} points in this window.</div>
          ) : null}
          <div>
            <div className="mb-2 flex items-center gap-2 text-xs font-medium text-zinc-300">
              <Activity className="size-3.5 text-zinc-500" aria-hidden="true" />
              Recent lifecycle events
            </div>
            {recentEvents.length === 0 ? (
              <div className="text-xs text-zinc-500">No lifecycle events in this window.</div>
            ) : (
              <div className="space-y-1.5">
                {recentEvents.map((event, index) => (
                  <div
                    key={`${event.timestamp}-${event.event_type}-${index}`}
                    className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-zinc-800 bg-zinc-900/30 px-3 py-2 text-xs"
                  >
                    <span className={`font-medium ${eventTone(event.event_type)}`}>{eventLabel(event.event_type)}</span>
                    <span className="min-w-0 flex-1 truncate text-zinc-500">{event.detail}</span>
                    <span className="tabular-nums text-zinc-500">{relativeTime(event.timestamp)}</span>
                  </div>
                ))}
              </div>
            )}
          </div>
        </div>
      ) : (
        <div className="text-xs text-zinc-500">No metrics available.</div>
      )}
    </Panel>
  );
}
