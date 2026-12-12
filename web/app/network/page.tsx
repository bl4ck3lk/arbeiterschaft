"use client";

import { useCallback, useEffect, useRef, useState } from "react";
import Shell from "../../lib/Shell";
import { get } from "../../lib/api";
import { Button, ErrorText, Input, Label, NativeSelect, PageHeader, Section } from "../../lib/ui";

type Request = {
  id: number; time: string; invocation: number | null; task: string | null; tool: string; method: string;
  url: string; host: string; address: string; outcome: "response" | "refused" | "failed"; status: number | null;
  error: string; duration_ms: number;
};
type Host = { host: string; requests: number; refused: number; failed: number; tasks: number; last: string };
type Filters = { host: string; task: string; tool: string; outcome: string };

const empty: Filters = { host: "", task: "", tool: "", outcome: "" };
const pageSize = 200;

function query(f: Filters, before?: number) {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) if (v) q.set(k, v);
  if (before) q.set("before", String(before));
  return q.toString();
}

function Result({ r }: { r: Request }) {
  if (r.outcome === "refused") return <span className="font-semibold text-destructive" title={r.error}>Refused</span>;
  if (r.outcome === "failed") return <span className="font-semibold" title={r.error}>Failed</span>;
  return <span className={r.status !== null && r.status >= 400 ? "font-semibold text-destructive" : ""}>{r.status}</span>;
}

const when = (t: string) => new Date(t).toLocaleString();

export default function Network() {
  const [filters, setFilters] = useState<Filters>(empty);
  const [formKey, setFormKey] = useState(0);
  const [requests, setRequests] = useState<Request[]>([]);
  const [hosts, setHosts] = useState<Host[]>([]);
  const [loading, setLoading] = useState(true);
  const [loadingMore, setLoadingMore] = useState(false);
  const [more, setMore] = useState(false);
  const [error, setError] = useState("");
  // Only the newest load may change the page, so a slow response for old filters is dropped.
  const latest = useRef(0);

  const load = useCallback(async (f: Filters, before?: number) => {
    const n = ++latest.current;
    if (before) {
      setLoadingMore(true);
    } else {
      setLoading(true);
      setLoadingMore(false);
      setMore(false);
    }
    const r = await get<{ requests: Request[]; hosts: Host[] }>(`/api/network?${query(f, before)}`);
    if (n !== latest.current) return;
    if (before) setLoadingMore(false);
    else setLoading(false);
    if (!r.ok) {
      setError(r.error ?? "Cannot load the network log.");
      if (!before) { setRequests([]); setHosts([]); }
      return;
    }
    setError("");
    setRequests((prev) => (before ? [...prev, ...r.data.requests] : r.data.requests));
    if (!before) setHosts(r.data.hosts);
    setMore(r.data.requests.length === pageSize);
  }, []);

  useEffect(() => {
    const t = new URLSearchParams(location.search).get("task")?.trim() ?? "";
    const f = { ...empty, task: t };
    setFilters(f);
    setFormKey((k) => k + 1);
    load(f);
    return () => { latest.current++; };
  }, [load]);

  function apply(next: Filters) {
    setFilters(next);
    setFormKey((k) => k + 1);
    setError("");
    load(next);
  }

  function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const d = new FormData(e.currentTarget);
    apply({ host: String(d.get("host")).trim().toLowerCase(), task: String(d.get("task")).trim(),
      tool: String(d.get("tool")), outcome: String(d.get("outcome")) });
  }

  const filtered = Object.values(filters).some(Boolean);

  return (
    <Shell active="Network">
      <PageHeader title="Network" />
      <p className="mb-6 max-w-2xl text-sm text-muted-foreground">
        Each request that web_search and web_fetch sent, including each redirect. Refused means the address check
        stopped the connection before it opened. URLs can contain task data. Rows are kept for 30 days.
      </p>

      <form key={formKey} onSubmit={submit} className="mb-8 grid gap-3 sm:grid-cols-2 lg:grid-cols-[1fr_1fr_10rem_10rem_auto] lg:items-end">
        <div className="space-y-1"><Label htmlFor="f-host">Host</Label>
          <Input id="f-host" name="host" defaultValue={filters.host} placeholder="example.com" /></div>
        <div className="space-y-1"><Label htmlFor="f-task">Task ID</Label>
          <Input id="f-task" name="task" defaultValue={filters.task} /></div>
        <div className="space-y-1"><Label htmlFor="f-tool">Tool</Label>
          <NativeSelect id="f-tool" name="tool" defaultValue={filters.tool}>
            <option value="">All</option><option value="web_fetch">web_fetch</option><option value="web_search">web_search</option>
          </NativeSelect></div>
        <div className="space-y-1"><Label htmlFor="f-outcome">Result</Label>
          <NativeSelect id="f-outcome" name="outcome" defaultValue={filters.outcome}>
            <option value="">All</option><option value="response">Response</option>
            <option value="refused">Refused</option><option value="failed">Failed</option>
          </NativeSelect></div>
        <div className="flex gap-2">
          <Button type="submit">Filter</Button>
          {filtered && <Button type="button" variant="outline" onClick={() => apply(empty)}>Clear</Button>}
        </div>
      </form>
      <ErrorText>{error}</ErrorText>

      <Section id="hosts-h" title="Hosts" description="Select a host to show only its requests.">
        {loading ? <p className="text-sm text-muted-foreground">Loading…</p>
          : hosts.length === 0 ? <p className="text-sm text-muted-foreground">{error ? "Could not load requests." : `No requests${filtered ? " match these filters" : " yet"}.`}</p>
          : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead className="text-xs uppercase tracking-[0.06em] text-muted-foreground">
                <tr><th className="py-2 pr-4">Host</th><th className="py-2 pr-4 text-right">Requests</th><th className="py-2 pr-4 text-right">Refused</th>
                  <th className="py-2 pr-4 text-right">Failed</th><th className="py-2 pr-4 text-right">Tasks</th><th className="py-2">Last</th></tr>
              </thead>
              <tbody className="divide-y divide-border">
                {hosts.map((h) => (
                  <tr key={h.host}>
                    <td className="py-2 pr-4"><button type="button" className="font-mono underline underline-offset-4" onClick={() => apply({ ...filters, host: h.host })}>{h.host}</button></td>
                    <td className="py-2 pr-4 text-right tabular-nums">{h.requests}</td>
                    <td className={`py-2 pr-4 text-right tabular-nums ${h.refused ? "font-semibold text-destructive" : ""}`}>{h.refused}</td>
                    <td className="py-2 pr-4 text-right tabular-nums">{h.failed}</td>
                    <td className="py-2 pr-4 text-right tabular-nums">{h.tasks}</td>
                    <td className="py-2 whitespace-nowrap text-muted-foreground">{when(h.last)}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
      </Section>

      <Section id="requests-h" title="Requests" description="Newest first.">
        {loading ? <p className="text-sm text-muted-foreground">Loading…</p>
          : requests.length === 0 ? <p className="text-sm text-muted-foreground">{error ? "Could not load requests." : `No requests${filtered ? " match these filters" : " yet"}.`}</p>
          : (
          <div className="overflow-x-auto">
            <table className="w-full text-left text-sm">
              <thead className="text-xs uppercase tracking-[0.06em] text-muted-foreground">
                <tr><th className="py-2 pr-4">Time</th><th className="py-2 pr-4">Tool</th><th className="py-2 pr-4">URL</th>
                  <th className="py-2 pr-4">Address</th><th className="py-2 pr-4">Result</th><th className="py-2 pr-4 text-right">ms</th><th className="py-2">Task</th></tr>
              </thead>
              <tbody className="divide-y divide-border align-top">
                {requests.map((r) => (
                  <tr key={r.id}>
                    <td className="py-2 pr-4 whitespace-nowrap text-muted-foreground">{when(r.time)}</td>
                    <td className="py-2 pr-4 font-mono text-xs">{r.tool}</td>
                    <td className="py-2 pr-4 font-mono text-xs break-all">{r.method} {r.url}
                      {r.error && <div className="mt-1 font-sans break-normal text-muted-foreground">{r.error}</div>}</td>
                    <td className="py-2 pr-4 font-mono text-xs whitespace-nowrap">{r.address || "—"}</td>
                    <td className="py-2 pr-4"><Result r={r} /></td>
                    <td className="py-2 pr-4 text-right tabular-nums">{r.duration_ms}</td>
                    <td className="py-2">{r.task ? <a className="font-mono text-xs underline underline-offset-4" href={`/tasks/${encodeURIComponent(r.task)}`}>{r.task}</a> : "—"}</td>
                  </tr>
                ))}
              </tbody>
            </table>
          </div>
        )}
        {more && requests.length > 0 && (
          <Button variant="outline" disabled={loadingMore} onClick={() => load(filters, requests[requests.length - 1].id)}>
            {loadingMore ? "Loading…" : "Load older requests"}
          </Button>
        )}
      </Section>
    </Shell>
  );
}
