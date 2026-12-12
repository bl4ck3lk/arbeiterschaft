"use client";

import { useEffect, useState } from "react";
import ModelPicker from "../../../lib/ModelPicker";
import Shell from "../../../lib/Shell";
import { get, put } from "../../../lib/api";
import { Button, Input, Label, PageHeader, Section, Textarea } from "../../../lib/ui";

type Hist = { id: number; author: string; at: string };
type Resource = { path: string; content: string };
type Latest = { revision: number; body: string; resources?: Resource[] };

export default function Editor() {
  const [kind, setKind] = useState(""), [name, setName] = useState("");
  const [base, setBase] = useState(0);
  const [saved, setSaved] = useState("");   // text of the revision the editor opened
  const [draft, setDraft] = useState("");
  const [savedResources, setSavedResources] = useState<Resource[]>([]);
  const [draftResources, setDraftResources] = useState<Resource[]>([]);
  const [hist, setHist] = useState<Hist[]>([]);
  const [problems, setProblems] = useState<string[]>([]);
  const [conflict, setConflict] = useState<Latest | null>(null);
  const [viewing, setViewing] = useState<{ id: number; body: string; resources?: Resource[] } | null>(null);
  const [profile, setProfile] = useState<any>(null);
  const [override, setOverride] = useState("");
  const [note, setNote] = useState("");

  useEffect(() => {
    const q = new URLSearchParams(location.search);
    setKind(q.get("kind") ?? ""); setName(q.get("name") ?? "");
  }, []);

  // sent: the revision and text that were just saved. The saved revision stays the base of the editor.
  // If the server holds a newer one, another browser saved too: the owner must resolve that, so the base does not move.
  const load = async (k: string, n: string, sent?: { rev: number; text: string; resources?: Resource[] }) => {
    const r = await get(`/api/definitions/${k}/${n}`);
    if (!r.ok) { setNote(r.error ?? "Not found"); return; }
    setHist(r.data.history);
    const res: Resource[] = Array.isArray(r.data.resources) ? r.data.resources : [];
    if (sent && r.data.revision !== sent.rev) {
      setConflict({ revision: r.data.revision, body: r.data.body, resources: res });
    } else {
      setBase(r.data.revision); setSaved(r.data.body);
      setDraft((cur) => (sent === undefined || cur === sent.text ? r.data.body : cur));
      if (k === "skill") {
        setSavedResources(res);
        setDraftResources((cur) => (sent === undefined || JSON.stringify(cur) === JSON.stringify(sent.resources) ? res : cur));
      }
    }
    if (k === "agent") get("/api/settings").then(s => s.ok && setOverride(s.data.overrides?.[n] ?? ""));
    if (k === "agent") get(`/api/agents/${n}/profile`).then((p) => p.ok && setProfile(p.data));
  };
  useEffect(() => { if (kind && name) load(kind, name); }, [kind, name]);

  async function save() {
    setProblems([]); setNote("");
    const sent = draft;
    const sentRes = kind === "skill" ? draftResources : undefined;
    const payload: Record<string, unknown> = { body: sent, base_revision: base };
    if (kind === "skill") payload.resources = draftResources;
    const r = await put(`/api/definitions/${kind}/${name}`, payload);
    if (r.ok) {
      const rev = (r.data as any).revision as number;
      setBase(rev); setSaved(sent);
      if (kind === "skill") setSavedResources(draftResources);
      setConflict(null); setNote(`Saved as revision ${rev}.`);
      load(kind, name, { rev, text: sent, resources: sentRes });
      return;
    }
    const d: any = r.data;
    if (r.status === 409) { setConflict(d.latest); get(`/api/definitions/${kind}/${name}`).then((h) => h.ok && setHist(h.data.history)); } // the draft stays in the editor
    else if (r.status === 422) setProblems(d.problems ?? [r.error]);
    else setNote(r.error ?? "Save failed");
  }

  const dirty = draft !== saved || (kind === "skill" && JSON.stringify(draftResources) !== JSON.stringify(savedResources));
  return (
    <Shell active="Agents">
      <a href="/definitions/" className="mb-2 inline-block text-sm text-muted-foreground underline underline-offset-4">All definitions</a>
      <PageHeader title={<>{kind} <span className="font-mono">{name}</span></>} />
      {kind === "agent" && profile && (
        <p className="-mt-4 mb-4 text-sm text-muted-foreground">
          Model: {profile.profile ? <><b>{profile.model ?? profile.profile}</b> (from {String(profile.source).replace("_", " ")})</> : <span className="text-destructive">{profile.error}</span>}

        </p>
      )}
      {kind === "agent" && <ModelPicker format={profile?.is_decision ? "systemone" : "llm"} value={override} inherited={profile?.is_decision ? "Use definition or decision default" : "Use definition or app default"} onApply={async selected => {
        const r = await put(`/api/settings/override/${name}`, {profile:selected});
        if (!r.ok) { setNote(r.error ?? "Could not change model"); return false; }
        setOverride(selected);
        const p = await get(`/api/agents/${name}/profile`); if (p.ok) setProfile(p.data);
        return true;
      }} />}
      <Label htmlFor="body" className="mt-4 mb-1.5">Markdown with front matter</Label>
      <Textarea id="body" value={draft} onChange={(e) => setDraft(e.target.value)} rows={18} spellCheck={false}
        className="font-mono" />
      {kind === "skill" && (
        <Section id="res-h" title="Bundled resources (L3)" className="mt-6">
          <p className="text-xs text-muted-foreground">Optional files under <code>references/</code>, <code>assets/</code> or <code>scripts/</code> loaded on demand via <code>load_skill_resource</code>.</p>
          <div className="space-y-3">
            {draftResources.map((res, idx) => (
              <div key={idx} className="space-y-2 rounded-lg border border-border bg-background p-3">
                <div className="flex items-center gap-2">
                  <Input value={res.path} onChange={(e) => { const next = [...draftResources]; next[idx] = { ...next[idx], path: e.target.value }; setDraftResources(next); }} placeholder="references/guide.md" aria-label="Resource path" className="font-mono text-xs" />
                  <Button type="button" variant="outline" size="sm" onClick={() => setDraftResources(draftResources.filter((_, j) => j !== idx))}>Remove</Button>
                </div>
                <Textarea value={res.content} onChange={(e) => { const next = [...draftResources]; next[idx] = { ...next[idx], content: e.target.value }; setDraftResources(next); }} rows={5} spellCheck={false} placeholder="File content…" aria-label="Resource content" className="font-mono text-xs" />
              </div>
            ))}
            <div>
              <Button type="button" variant="outline" size="sm" onClick={() => setDraftResources([...draftResources, { path: draftResources.length === 0 ? "references/notes.md" : `references/file-${draftResources.length + 1}.md`, content: "" }])}>+ Add resource file</Button>
            </div>
          </div>
        </Section>
      )}
      {problems.length > 0 && (
        <ul role="alert" className="mt-2 list-disc pl-5 text-sm text-destructive">{problems.map((p) => <li key={p}>{p}</li>)}</ul>
      )}
      {conflict && (
        <div role="alert" className="mt-3 rounded-lg border border-amber-300 bg-amber-50 p-3 text-sm">
          <p>Someone saved revision {conflict.revision} while you edited. Nothing was saved. Your draft is still in the editor.</p>
          <pre className="mt-2 max-h-60 overflow-auto whitespace-pre-wrap rounded-md bg-background p-2 font-mono text-xs">{conflict.body}</pre>
          <Button variant="outline" size="sm" className="mt-2" onClick={() => { setBase(conflict.revision); setSaved(conflict.body); if (kind === "skill" && conflict.resources) setSavedResources(conflict.resources); setConflict(null); }}>
            Keep my draft on top of revision {conflict.revision}
          </Button>
        </div>
      )}
      <div className="mt-3 flex items-center gap-3">
        <Button size="sm" disabled={!dirty} onClick={save}>Save</Button>
        {dirty && <span className="text-sm text-muted-foreground">Unsaved changes</span>}
        <span aria-live="polite" className="text-sm text-green-700">{note}</span>
      </div>
      <Section id="hist-h" title="History" className="mt-8">
        <ul className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-background text-sm">
          {hist.map((h) => (
            <li key={h.id} className="flex items-center justify-between p-2">
              <span>r{h.id} · {h.author} · {new Date(h.at).toLocaleString()}{h.id === hist[0]?.id ? " (current)" : h.id === base ? " (your editor starts from this)" : ""}</span>
              <Button variant="outline" size="sm" onClick={async () => { const r = await get(`/api/definitions/${kind}/${name}/revisions/${h.id}`); if (r.ok) setViewing({ id: h.id, body: r.data.body, resources: r.data.resources }); }}>View</Button>
            </li>
          ))}
        </ul>
        {viewing && (
          <div className="mt-3">
            <p className="text-sm">Revision r{viewing.id}</p>
            <pre className="max-h-60 overflow-auto whitespace-pre-wrap rounded bg-background p-2 font-mono text-xs">{viewing.body}</pre>
            {viewing.resources && viewing.resources.length > 0 && (
              <p className="mt-1 text-xs text-muted-foreground">Bundled resources: {viewing.resources.map((x) => x.path).join(", ")}</p>
            )}
            <Button variant="outline" size="sm" className="mt-2" onClick={() => { setDraft(viewing.body); if (kind === "skill" && viewing.resources) setDraftResources(viewing.resources); }}>Copy into editor</Button>
          </div>
        )}
      </Section>
    </Shell>
  );
}
