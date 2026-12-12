"use client";

import { useEffect, useState } from "react";
import ModelPicker from "../lib/ModelPicker";
import Shell from "../lib/Shell";
import { get, post } from "../lib/api";
import { Badge, Button, ErrorText, Input, Label, NativeSelect, PageHeader, Pill, Textarea } from "../lib/ui";

type Task = { id: string; title: string; status: string; created_at: string; needs: string };
type Def = { kind: string; name: string; description: string; is_decision?: boolean };
type DraftQuestion = {
  id: number;
  key: string;
  type: "choice" | "score" | "noul";
  instructions: string;
  choices: { label: string; desc: string }[];
  levels: string[];
};
const STATUSES = ["running", "needs_input", "paused", "budget_exhausted", "completed", "completed_with_errors", "failed", "cancelled"];

const makeStarterQuestion = (id: number): DraftQuestion => ({
  id,
  key: id === 1 ? "route" : `question_${id}`,
  type: "choice",
  instructions: "",
  choices: [
    { label: "option_a", desc: "" },
    { label: "option_b", desc: "" },
  ],
  levels: ["low", "medium", "high"],
});

export default function Home() {
  const [tasks, setTasks] = useState<Task[] | null>(null);
  const [mode, setMode] = useState<"standard" | "decision">("standard");
  const [decisionSource, setDecisionSource] = useState<"adhoc" | "agent">("adhoc");
  const [decisionAgents, setDecisionAgents] = useState<Def[]>([]);
  const [selectedAgent, setSelectedAgent] = useState("");
  const [draftQuestions, setDraftQuestions] = useState<DraftQuestion[]>([makeStarterQuestion(1)]);
  const [nextQId, setNextQId] = useState(2);
  const [profile, setProfile] = useState("");
  const [decisionProfile, setDecisionProfile] = useState("");
  const [text, setText] = useState("");
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [needsSetup, setNeedsSetup] = useState(false);
  useEffect(() => {
    get<{ default_profile: string; scripted_enabled: boolean }>("/api/settings").then(r => {
      if (r.ok) setNeedsSetup(!r.data.default_profile && !r.data.scripted_enabled);
    });
    get<Def[]>("/api/definitions").then(r => {
      if (r.ok) {
        const decs = r.data.filter(d => d.kind === "agent" && d.is_decision);
        setDecisionAgents(decs);
        if (decs.length > 0) setSelectedAgent(cur => cur || decs[0].name);
      }
    });
  }, []);
  const [defaults, setDefaults] = useState<{ tokens: number; turns: number } | null>(null);
  useEffect(() => { get<{ tokens: number; turns: number }>("/api/settings/budget").then((r) => r.ok && setDefaults(r.data)); }, []);

  const [q, setQ] = useState("");
  const [status, setStatus] = useState("");
  useEffect(() => {
    const load = () => get<Task[]>(`/api/tasks?q=${encodeURIComponent(q)}&status=${status}`).then((r) => r.ok && setTasks(r.data));
    load();
    const t = setInterval(load, 3000);
    return () => clearInterval(t);
  }, [q, status]);

  function updateQ(id: number, patch: Partial<DraftQuestion>) {
    setDraftQuestions(cur => cur.map(item => item.id === id ? { ...item, ...patch } : item));
  }

  async function create(e: React.FormEvent) {
    e.preventDefault();
    setBusy(true); setError("");
    const f = new FormData(e.currentTarget as HTMLFormElement);
    const t = Number(f.get("tokens")), n = Number(f.get("turns"));
    // Send an override only when the owner changed the defaults.
    const limits = defaults && (t !== defaults.tokens || n !== defaults.turns) ? { tokens: t, turns: n } : undefined;
    let body: Record<string, unknown> = { input: text, limits, model_profile: profile };
    if (mode === "decision") {
      if (decisionSource === "agent") {
        if (!selectedAgent) {
          setError("Choose a saved decision agent or switch to ad-hoc questions.");
          setBusy(false);
          return;
        }
        body = { input: text, agent: selectedAgent, limits, model_profile: decisionProfile };
      } else {
        const qs: Record<string, unknown> = {};
        for (const item of draftQuestions) {
          const k = item.key.trim();
          if (!k) { setError("Every question needs a name."); setBusy(false); return; }
          if (qs[k]) { setError(`Duplicate question name "${k}".`); setBusy(false); return; }
          if (item.type === "choice") {
            const criteria: Record<string, string> = {};
            for (const c of item.choices) {
              const lbl = c.label.trim();
              if (lbl) criteria[lbl] = c.desc.trim();
            }
            qs[k] = { type: "choice", instructions: item.instructions, criteria };
          } else if (item.type === "score") {
            qs[k] = { type: "score", instructions: item.instructions, criteria: item.levels.map(lv => lv.trim()).filter(Boolean) };
          } else {
            qs[k] = { type: "noul", instructions: item.instructions };
          }
        }
        body = { input: text, questions: qs, limits, model_profile: decisionProfile };
      }
    }
    const r = await post("/api/tasks", body);
    if (r.ok) location.assign(`/tasks/${(r.data as any).id}`);
    else { setError(r.error ?? "Failed"); setBusy(false); }
  }

  return (
    <Shell active="Tasks">
      <PageHeader title="Tasks" />
      {needsSetup && <section className="mb-5 rounded-xl bg-card p-4 ring-1 ring-foreground/10">
        <h2 className="font-semibold">Connect your AI provider to get started</h2>
        <p className="my-2 text-sm">Choose the provider and model that will answer your tasks.</p>
        <a href="/setup/" className="text-sm font-semibold underline underline-offset-4">Continue setup →</a>
      </section>}
      <form onSubmit={create} className="space-y-3 rounded-xl bg-card p-4 ring-1 ring-foreground/10">
        <div className="flex flex-wrap items-center gap-2">
          <Button type="button" size="sm" variant={mode === "standard" ? "default" : "outline"} onClick={() => { setMode("standard"); setError(""); }}>Standard task</Button>
          <Button type="button" size="sm" variant={mode === "decision" ? "default" : "outline"} onClick={() => { setMode("decision"); setError(""); }}>Decision task</Button>
        </div>
        <Label htmlFor="new-task">{mode === "decision" ? "State to evaluate" : "New task"}</Label>
        <Textarea id="new-task" required value={text} onChange={(e) => setText(e.target.value)} rows={3}
          placeholder={mode === "decision" ? "Paste the text, JSON or situation to evaluate" : "Describe what you want done"} />
        {mode === "decision" && (
          <div className="space-y-3 rounded-lg border border-border bg-background p-3">
            {decisionAgents.length > 0 && (
              <div className="flex flex-wrap items-center gap-2 text-xs">
                <span className="text-muted-foreground">Questions:</span>
                <Button type="button" size="sm" variant={decisionSource === "adhoc" ? "default" : "outline"} onClick={() => setDecisionSource("adhoc")}>Ad-hoc</Button>
                <Button type="button" size="sm" variant={decisionSource === "agent" ? "default" : "outline"} onClick={() => setDecisionSource("agent")}>Saved decision agent</Button>
              </div>
            )}
            {decisionSource === "agent" && decisionAgents.length > 0 ? (
              <div className="grid gap-1.5">
                <Label htmlFor="decision-agent">Decision agent</Label>
                <NativeSelect id="decision-agent" value={selectedAgent} onChange={e => setSelectedAgent(e.target.value)}>
                  {decisionAgents.map(a => <option key={a.name} value={a.name}>{a.name}{a.description ? ` — ${a.description}` : ""}</option>)}
                </NativeSelect>
              </div>
            ) : (
              <div className="space-y-3">
                {draftQuestions.map((item, idx) => (
                  <div key={item.id} className="space-y-2 rounded-md border border-border p-3">
                    <div className="flex flex-wrap items-end gap-2">
                      <Label className="grid min-w-0 flex-1 gap-1 text-xs">Question name<Input required value={item.key} onChange={e => updateQ(item.id, { key: e.target.value })} placeholder="e.g. route" /></Label>
                      <Label className="grid w-36 gap-1 text-xs">Type
                        <NativeSelect value={item.type} onChange={e => updateQ(item.id, { type: e.target.value as DraftQuestion["type"] })}>
                          <option value="choice">choice</option>
                          <option value="score">score</option>
                          <option value="noul">noul (yes/no)</option>
                        </NativeSelect>
                      </Label>
                      {draftQuestions.length > 1 && <Button type="button" variant="outline" size="sm" onClick={() => setDraftQuestions(cur => cur.filter(x => x.id !== item.id))}>Remove</Button>}
                    </div>
                    <Label className="grid gap-1 text-xs">Instructions<Input required value={item.instructions} onChange={e => updateQ(item.id, { instructions: e.target.value })} placeholder={idx === 0 ? "Which team should handle this?" : "What should the model decide?"} /></Label>
                    {item.type === "choice" && (
                      <div className="space-y-1.5">
                        <div className="text-xs text-muted-foreground">Options (at least 2)</div>
                        {item.choices.map((c, ci) => (
                          <div key={ci} className="flex gap-2">
                            <Input value={c.label} onChange={e => { const next = [...item.choices]; next[ci] = { ...next[ci], label: e.target.value }; updateQ(item.id, { choices: next }); }} placeholder="label" className="w-36" />
                            <Input value={c.desc} onChange={e => { const next = [...item.choices]; next[ci] = { ...next[ci], desc: e.target.value }; updateQ(item.id, { choices: next }); }} placeholder="criteria description" className="flex-1" />
                            {item.choices.length > 2 && <Button type="button" variant="outline" size="sm" onClick={() => updateQ(item.id, { choices: item.choices.filter((_, j) => j !== ci) })}>×</Button>}
                          </div>
                        ))}
                        <Button type="button" variant="ghost" size="sm" onClick={() => updateQ(item.id, { choices: [...item.choices, { label: "", desc: "" }] })}>+ Add option</Button>
                      </div>
                    )}
                    {item.type === "score" && (
                      <div className="space-y-1.5">
                        <div className="text-xs text-muted-foreground">Ordered levels (2 to 10, lowest to highest)</div>
                        {item.levels.map((lv, li) => (
                          <div key={li} className="flex gap-2">
                            <Input value={lv} onChange={e => { const next = [...item.levels]; next[li] = e.target.value; updateQ(item.id, { levels: next }); }} placeholder={`Level ${li + 1}`} className="flex-1" />
                            {item.levels.length > 2 && <Button type="button" variant="outline" size="sm" onClick={() => updateQ(item.id, { levels: item.levels.filter((_, j) => j !== li) })}>×</Button>}
                          </div>
                        ))}
                        {item.levels.length < 10 && <Button type="button" variant="ghost" size="sm" onClick={() => updateQ(item.id, { levels: [...item.levels, ""] })}>+ Add level</Button>}
                      </div>
                    )}
                  </div>
                ))}
                <Button type="button" variant="outline" size="sm" onClick={() => { setDraftQuestions(cur => [...cur, makeStarterQuestion(nextQId)]); setNextQId(n => n + 1); }}>+ Add question</Button>
              </div>
            )}
          </div>
        )}
        {mode === "decision"
          ? <ModelPicker format="systemone" value={decisionProfile} inherited="Decision default" onApply={async p => { setDecisionProfile(p); return true; }} />
          : <ModelPicker format="llm" value={profile} inherited="Agent default" onApply={async p => { setProfile(p); return true; }} />}
        {defaults && (
          <details className="text-sm">
            <summary className="cursor-pointer text-muted-foreground hover:text-foreground">Limits for this task</summary>
            <div className="mt-3 flex gap-3">
              <Label className="grid gap-1 text-xs">Tokens<Input name="tokens" type="number" defaultValue={defaults.tokens} className="w-32" /></Label>
              <Label className="grid gap-1 text-xs">Turns<Input name="turns" type="number" defaultValue={defaults.turns} className="w-20" /></Label>
            </div>
          </details>
        )}
        <ErrorText>{error}</ErrorText>
        {error.includes("Settings") && <a href="/settings/" className="text-sm underline underline-offset-4">Open Settings</a>}
        <div><Button type="submit" disabled={busy} size="sm">{mode === "decision" ? "Run decision" : "Start task"}</Button></div>
      </form>
      <div className="mt-8 flex gap-2">
        <Input type="search" aria-label="Search tasks" placeholder="Search titles" value={q} onChange={(e) => setQ(e.target.value)} />
        <NativeSelect aria-label="Filter by status" value={status} onChange={(e) => setStatus(e.target.value)} className="w-44 shrink-0">
          <option value="">All statuses</option>
          {STATUSES.map((s) => <option key={s} value={s}>{s.replaceAll("_", " ")}</option>)}
        </NativeSelect>
      </div>
      <ul className="mt-3 divide-y divide-border overflow-hidden rounded-xl border border-border bg-card">
        {tasks === null && <li className="p-3 text-sm text-muted-foreground">Loading…</li>}
        {tasks?.length === 0 && <li className="p-3 text-sm text-muted-foreground">{q || status ? "No task matches." : "No tasks yet."}</li>}
        {tasks?.map((t) => (
          <li key={t.id}>
            <a href={`/tasks/${t.id}`} className="flex items-center justify-between gap-3 p-3 text-sm transition-colors hover:bg-muted/50">
              <span className="truncate">{t.title}</span><span className="flex shrink-0 items-center gap-2">{t.needs && t.status !== "needs_input" && <Pill>{t.needs === "question" ? "Needs input" : "Approval needed"}</Pill>}<Badge status={t.status} /></span>
            </a>
          </li>
        ))}
      </ul>
    </Shell>
  );
}
