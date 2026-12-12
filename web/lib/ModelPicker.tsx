"use client";

import { useEffect, useRef, useState } from "react";
import ModelDialog from "./ModelDialog";
import { RefreshCw } from "lucide-react";
import { get, post } from "./api";
import { Button, ErrorText, Input, Label, NativeSelect } from "./ui";

type Connection = { id: number; name: string; api_format?: string; base_url?: string };
type Profile = { name: string; connection_id: number; model: string; mode?: string };
type Catalog = Connection & { models: string[]; error?: string };
const modelValue = (connection: number, model: string) => JSON.stringify([connection, model]);

export default function ModelPicker({ value, inherited, onApply, format = "llm" }: {
  value: string; inherited: string; onApply: (profile: string) => Promise<boolean>; format?: "llm" | "systemone";
}) {
  const matchesFormat = (c: Connection) => format === "systemone" ? c.api_format !== "anthropic" : c.api_format !== "systemone";
  const [connections, setConnections] = useState<Connection[]>([]);
  const [profiles, setProfiles] = useState<Profile[]>([]);
  const [catalog, setCatalog] = useState<Catalog[]>([]);
  const [open, setOpen] = useState(false);
  const [manual, setManual] = useState(false);
  const [connection, setConnection] = useState("");
  const [model, setModel] = useState("");
  const [refresh, setRefresh] = useState(0);
  const [loading, setLoading] = useState(false);
  const [busy, setBusy] = useState(false);
  const applying = useRef(false);
  const [error, setError] = useState("");

  useEffect(() => {
    let cancelled = false;
    Promise.all([get<Connection[]>("/api/connections"), get<Profile[]>("/api/profiles")]).then(([c,p]) => {
      if (cancelled) return;
      if (c.ok) setConnections(c.data.filter(matchesFormat)); else setError(c.error ?? "Could not load providers");
      if (p.ok) setProfiles(p.data); else setError(p.error ?? "Could not load models");
    });
    return () => { cancelled = true; };
  }, [value, open, format]);

  useEffect(() => {
    if (!open) return;
    let cancelled = false;
    setLoading(true); setCatalog([]);
    get<Connection[]>("/api/connections").then(async result => {
      if (cancelled) return;
      if (!result.ok) { setError(result.error ?? "Could not load providers"); setLoading(false); return; }
      const filtered = result.data.filter(matchesFormat);
      setConnections(filtered);
      setCatalog(filtered.map(c => ({...c, models:[]})));
      await Promise.all(filtered.map(async c => {
        const q = format === "systemone" ? "?mode=decision" : "?tools=true";
        const r = await get<{models: string[]}>(`/api/connections/${c.id}/models${q}`);
        if (!cancelled) setCatalog(previous => previous.map(entry => entry.id === c.id
          ? {...c, models:r.ok ? [...new Set(r.data.models)] : [], error:r.ok ? undefined : r.error ?? "Could not load models"}
          : entry));
      }));
      if (!cancelled) setLoading(false);
    });
    return () => { cancelled = true; };
  }, [open, refresh, format]);

  async function apply(connectionID?: number, modelID?: string) {
    if (applying.current) return;
    applying.current = true; setBusy(true); setError("");
    try {
      let name = "";
      if (connectionID !== undefined) {
        const r = await post("/api/model-selection", { connection_id:connectionID, model:modelID, mode: format === "systemone" ? "decision" : "chat" });
        if (!r.ok) { setError(r.error ?? "Could not select model"); return; }
        name = r.data.profile;
      }
      if (await onApply(name)) { setOpen(false); setManual(false); }
      else setError("Could not apply this model. Close the selector to see the page error.");
    } catch { setError("Could not apply the model. Try again."); }
    finally { applying.current = false; setBusy(false); }
  }
  const current = profiles.find(p => p.name === value);
  const selected = current ? modelValue(current.connection_id,current.model) : value ? "unavailable" : "";
  const label = current?.model ?? (value ? "Saved model unavailable" : inherited);
  const sameMode = current ? (format === "systemone") === (current.mode === "decision") : false;
  const items = [{value:"", model:inherited, provider:"Automatic"}, ...catalog.flatMap(c => {
    const models = sameMode && current?.connection_id === c.id && !c.models.includes(current.model) ? [current.model,...c.models] : c.models;
    return models.map(m => ({value:modelValue(c.id,m), model:m, provider:c.name}));
  })];
  return <div className="space-y-2">
    <ModelDialog open={open} onOpenChange={next => { setOpen(next); if (next) setManual(false); }} label={label} value={selected} items={items} loading={loading} busy={busy} error={error}
      onSelect={next => { if (next === "") void apply(); else { const [id,m] = JSON.parse(next) as [number,string]; void apply(id,m); } }}>
      {catalog.filter(c => c.error).map(c => <p key={c.id} role="status" className="mb-2 text-xs text-destructive">{c.name}: {c.error}</p>)}
      <div className="flex flex-wrap gap-2">
        <Button type="button" variant="ghost" size="sm" disabled={loading || busy} onClick={() => setRefresh(n => n+1)}><RefreshCw className="size-3.5" />Refresh</Button>
        <Button type="button" variant="ghost" size="sm" disabled={busy} onClick={() => { setConnection(current ? String(current.connection_id) : connections[0] ? String(connections[0].id) : ""); setModel(current?.model ?? ""); setManual(!manual); }}>Enter model ID</Button>
        {!loading && !connections.length && <a href="/settings/" className="text-sm underline">Add a provider in Settings</a>}
      </div>
      {manual && <fieldset disabled={busy} className="mt-3 grid gap-3">
        <Label className="grid gap-1">Provider<NativeSelect value={connection} onChange={e => setConnection(e.target.value)}><option value="">Choose provider</option>{connections.map(c => <option key={c.id} value={c.id}>{c.name}</option>)}</NativeSelect></Label>
        <Label className="grid gap-1">Exact model ID<Input value={model} onChange={e => setModel(e.target.value)} /></Label>
        <Button type="button" size="sm" disabled={!connection || !model.trim()} onClick={() => apply(Number(connection),model)}>Use model</Button>
      </fieldset>}
    </ModelDialog>
    {!open && <ErrorText>{error}</ErrorText>}
  </div>;
}
