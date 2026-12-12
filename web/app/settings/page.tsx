"use client";

import { useCallback, useEffect, useState } from "react";
import Shell from "../../lib/Shell";
import { del, get, post, put } from "../../lib/api";
import { Button, ErrorText, Input, Label, PageHeader, Pill, Section } from "../../lib/ui";

import ModelPicker from "../../lib/ModelPicker";
import ProviderSetup from "./ProviderSetup";

type Conn = { id: number; name: string; api_format: string; base_url: string; has_key: boolean; key_env: string; key_available: boolean; profiles: number };

export default function Settings() {
  const [conns, setConns] = useState<Conn[]>([]);
  const [profiles, setProfiles] = useState<{id:number; name:string; model:string; connection_id:number; mode?:string}[]>([]);
  const [def, setDef] = useState("");
  const [decDef, setDecDef] = useState("");
  const [tests, setTests] = useState<Record<number,string>>({});
  const [error, setError] = useState("");
  const [rotating, setRotating] = useState<number | null>(null);
  const [newKey, setNewKey] = useState("");
  const [servers, setServers] = useState<any[]>([]);
  const [budget, setBudget] = useState<{ tokens: number; turns: number } | null>(null);
  const [toolList, setToolList] = useState<any[]>([]);
  const [searchKeySet, setSearchKeySet] = useState(false);
  const [searchStatus, setSearchStatus] = useState("");

  const load = useCallback(async () => {
    const [c, s, m, t, p] = await Promise.all([get("/api/connections"), get("/api/settings"), get("/api/mcp-servers"), get("/api/tools"), get("/api/profiles")]);
    get<{ tokens: number; turns: number }>("/api/settings/budget").then((b) => b.ok && setBudget(b.data));
    if (m.ok) setServers(m.data); if (t.ok) setToolList(t.data);
    if (c.ok) setConns(c.data); if (p.ok) setProfiles(p.data);
    if (s.ok) { setDef(s.data.default_profile); setDecDef(s.data.default_decision_profile ?? ""); setSearchKeySet(!!s.data.search_key_set); }
  }, []);
  useEffect(() => { load(); }, [load]);

  async function act(p: Promise<{ ok: boolean; error?: string }>) {
    const r = await p; setError(r.ok ? "" : r.error ?? "Failed"); if (r.ok) load();
  }

  async function saveBudget(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault(); const f = new FormData(e.currentTarget);
    const r = await put("/api/settings/budget", { tokens: Number(f.get("tokens")), turns: Number(f.get("turns")) });
    setError(r.ok ? "" : r.error ?? "Failed");
  }
  async function saveSearchKey(key: string, form?: HTMLFormElement) {
    const r = await put("/api/settings/search-key", { key }); const d = r.data as { search_key_set?: boolean };
    setError(r.ok ? "" : r.error ?? "Failed");
    if (r.ok) { setSearchKeySet(!!d.search_key_set); setSearchStatus(d.search_key_set ? "Key saved" : "Key removed"); form?.reset(); }
  }
  async function addServer(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault(); const f = new FormData(e.currentTarget); const form = e.currentTarget;
    const r = await post("/api/mcp-servers", { name: f.get("name"), url: f.get("url"), token: f.get("token") });
    const d: any = r.data;
    setError(r.ok ? (d.warning ? `Added, but discovery failed: ${d.warning}` : "") : r.error ?? "Failed");
    if (r.ok) { form.reset(); load(); }
  }
  return (
    <Shell active="Settings">
      <PageHeader title="Settings" />
      <ErrorText>{error}</ErrorText>

      <Section id="conn-h" title="Providers">
        <ul className="divide-y divide-border overflow-hidden rounded-sm border border-border bg-background">
          {conns.length === 0 && <li className="p-3 text-sm text-muted-foreground">No connections yet.</li>}
          {conns.map((c) => (
            <li key={c.id} className="flex flex-wrap items-center gap-2 p-3 text-sm [overflow-wrap:anywhere]">
              <span className="font-medium">{c.name}</span>
              <span className="text-muted-foreground">{c.api_format} · {c.base_url || "built-in"}</span>
              <span className="text-muted-foreground">{c.key_env ? `${c.key_env} — ${c.key_available ? "Available" : "Not set or not exposed"}` : c.has_key ? "key stored" : "no key"}</span>
              <span className="flex w-full min-w-0 flex-wrap gap-2 md:ml-auto md:w-auto [&_button]:min-h-11 md:[&_button]:min-h-8">
                {rotating === c.id ? (
                  <form className="flex w-full min-w-0 flex-wrap gap-2 md:w-auto md:flex-nowrap" onSubmit={(ev) => { ev.preventDefault(); if (newKey) act(put(`/api/connections/${c.id}`, { name: c.name, base_url: c.base_url, key: newKey })); setRotating(null); setNewKey(""); }}>
                    <Input type="password" autoComplete="off" autoFocus value={newKey} onChange={(ev) => setNewKey(ev.target.value)} aria-label={`New key for ${c.name}`} placeholder="New key (replaces the stored key)" />
                    <Button type="submit" size="sm">Save key</Button>
                    <Button type="button" variant="outline" size="sm" onClick={() => { setRotating(null); setNewKey(""); }}>Cancel</Button>
                  </form>
                ) : <Button variant="outline" size="sm" onClick={() => setRotating(c.id)}>Rotate key</Button>}
                {(c.has_key || c.key_env) && <Button variant="outline" size="sm" onClick={() => act(put(`/api/connections/${c.id}`, { name: c.name, base_url: c.base_url, clear_key: true }))}>Remove key</Button>}
                <Button variant="outline" size="sm" onClick={() => act(del(`/api/connections/${c.id}`))}>Delete</Button>
              </span>
              {c.profiles > 0 && <details className="w-full">
                <summary className="cursor-pointer text-xs">Saved models ({c.profiles})</summary>
                <p className="my-2 text-xs text-muted-foreground">Deleting a saved model leaves any task or agent that uses it needing another model.</p>
                {profiles.filter(p => p.connection_id === c.id).map(p => <div key={p.id} className="flex flex-wrap items-center gap-2 py-1"><span>{p.model}</span>{p.mode === "decision" && <Pill>Decision</Pill>}<span role="status">{tests[p.id]}</span><Button type="button" variant="outline" size="sm" onClick={async () => {
                  setTests(t => ({...t,[p.id]:"Testing…"}));
                  const r = await post(`/api/profiles/${p.id}/test`);
                  setTests(t => ({...t,[p.id]: r.ok && r.data.ok ? "Works" : r.data.error ?? r.error ?? "Failed"}));
                }}>{p.mode === "decision" || c.api_format === "systemone" ? "Test decision call (may incur a charge)" : "Test tool call (may incur a charge)"}</Button><Button type="button" variant="outline" size="sm" onClick={() => act(del(`/api/profiles/${p.id}`))}>Delete saved model</Button></div>)}
              </details>}
            </li>
          ))}
        </ul>
        <details open={conns.length === 0}>
          <summary className="w-fit cursor-pointer py-3 text-sm leading-5 font-semibold">Add provider</summary>
          <ProviderSetup onSaved={load} />
        </details>
      </Section>

      <Section id="default-model-h" title="Default model">
        <p className="text-sm text-muted-foreground">Used when an agent or task has no model override.</p>
        <ModelPicker format="llm" value={def} inherited="No default model" onApply={async profile => {
          const r = await put("/api/settings/default-profile", {profile});
          setError(r.ok ? "" : r.error ?? "Could not change default");
          if (r.ok) load(); return r.ok;
        }} />
      </Section>

      <Section id="default-decision-model-h" title="Default decision model">
        <p className="text-sm text-muted-foreground">Used for decision tasks and decision agents (such as Jev via System One) when no override is set.</p>
        <ModelPicker format="systemone" value={decDef} inherited="No default decision model" onApply={async profile => {
          const r = await put("/api/settings/default-decision-profile", {profile});
          setError(r.ok ? "" : r.error ?? "Could not change default decision model");
          if (r.ok) load(); return r.ok;
        }} />
      </Section>

      <Section id="budget-h" title="Task limits">
        <p className="text-sm text-muted-foreground">Defaults for new tasks. A task can override them when it starts. A part of the token limit is held back for a wrap-up call.</p>
        {budget && (
          <form onSubmit={saveBudget} key={`${budget.tokens}-${budget.turns}`} className="flex flex-wrap items-end gap-2">
            <Label className="grid gap-1 text-xs">Tokens<Input name="tokens" type="number" defaultValue={budget.tokens} className="w-32" /></Label>
            <Label className="grid gap-1 text-xs">Turns<Input name="turns" type="number" defaultValue={budget.turns} className="w-20" /></Label>
            <Button type="submit" size="sm">Save limits</Button>
          </form>
        )}
      </Section>

      <Section id="web-h" title="Web search">
        <p className="text-sm text-muted-foreground">
          The built-in <code>web_search</code> tool uses a Brave Search API key. Each search can incur a charge from Brave.
          <code> web_fetch</code> reads public pages without a key and asks for approval before each fetch unless an agent rule allows it.
        </p>
        <p className="text-sm" role="status">{searchKeySet ? "A key is stored." : "No key stored. web_search reports that it is not set up."} {searchStatus}</p>
        <form className="flex flex-wrap gap-2" onSubmit={(ev) => { ev.preventDefault(); const f = new FormData(ev.currentTarget); const k = String(f.get("key") ?? "").trim(); if (k) saveSearchKey(k, ev.currentTarget); }}>
          <Input name="key" type="password" autoComplete="off" required placeholder={searchKeySet ? "New key (replaces the stored key)" : "Brave Search API key"} aria-label="Brave Search API key" className="w-80" />
          <Button type="submit" size="sm">{searchKeySet ? "Replace key" : "Save key"}</Button>
          {searchKeySet && <Button type="button" variant="outline" size="sm" onClick={() => saveSearchKey("")}>Remove key</Button>}
        </form>
      </Section>

      <Section id="mcp-h" title="External tools (MCP)">
        <ul className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-background">
          {servers.length === 0 && <li className="p-3 text-sm text-muted-foreground">No MCP servers yet.</li>}
          {servers.map((s) => (
            <li key={s.id} className="p-3 text-sm">
              <div className="flex flex-wrap items-center gap-2">
                <span className="font-medium">{s.name}</span>
                <span className={s.status === "ok" ? "text-green-700" : "text-destructive"}>{s.status}</span>
                <span className="text-muted-foreground">{s.url} · {s.tools} tools</span>
                <span className="ml-auto flex gap-2">
                  <Button variant="outline" size="sm" onClick={async () => { const r = await post(`/api/mcp-servers/${s.id}/refresh`); const d: any = r.data; setError(d.ok === false ? `Refresh failed: ${d.error}` : ""); load(); }}>Refresh</Button>
                  <Button variant="outline" size="sm" onClick={() => act(del(`/api/mcp-servers/${s.id}`))}>Remove</Button>
                </span>
              </div>
              {s.last_error && <p className="mt-1 text-xs text-destructive">{s.last_error}</p>}
              <ul className="mt-1 text-xs">
                {toolList.filter((t) => t.source === s.name).map((t) => (
                  <li key={t.identity}><code>{t.identity}</code> {t.available ? "" : <span className="text-destructive">unavailable: {t.reason}</span>}</li>
                ))}
              </ul>
            </li>
          ))}
        </ul>
        <form onSubmit={addServer} className="grid gap-2 sm:grid-cols-2">
          <Input name="name" required pattern="[a-z][a-z0-9-]{0,30}" title="lowercase letters, digits, dashes" placeholder="Name, e.g. files" aria-label="MCP server name" />
          <Input name="url" required placeholder="https://host/mcp" aria-label="MCP server URL" />
          <Input name="token" type="password" autoComplete="off" placeholder="Bearer token (optional)" aria-label="MCP token" />
          <div><Button type="submit" size="sm">Add server</Button></div>
        </form>
        <p className="text-xs text-muted-foreground">New external tools ask for approval by default. Assign tools to an agent in its definition (<code>tools:</code>).</p>
      </Section>

    </Shell>
  );
}
