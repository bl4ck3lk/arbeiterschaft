"use client";

import { useEffect, useState } from "react";
import ModelPicker from "../../lib/ModelPicker";
import Shell from "../../lib/Shell";
import { get, post, put } from "../../lib/api";
import { Badge, Button, ErrorText, Input, Label, PageHeader } from "../../lib/ui";

type Ev = { id: number; type: string; payload: any; at: string };
type Inv = { id: number; tool: string; args: any; args_text: string; args_sha256: string; status: string; decision: string; decision_source: string };
type Detail = { task: { id: string; title: string; input: string; status: string; model_profile: string; agent?: string; is_decision?: boolean; questions?: Record<string, any> }; attempts: any[]; invocations: Inv[]; runs: any[]; questions: any[]; budget: { tokens: number; turns: number; tokens_spent: number; tokens_reserved: number; turns_used: number; estimated: boolean } };

// One static shell serves every /tasks/<id> URL. The ID is read from the path.
export default function TaskPage() {
  const [id, setId] = useState("");
  const [detail, setDetail] = useState<Detail | null>(null);
  const [events, setEvents] = useState<Ev[]>([]);
  const [live, setLive] = useState<Record<string, string>>({});
  const [missing, setMissing] = useState(false);
  const [error, setError] = useState("");

  useEffect(() => setId(location.pathname.split("/").filter(Boolean)[1] ?? ""), []);

  useEffect(() => {
    if (!id) return;
    const refresh = () => get<Detail>(`/api/tasks/${id}`).then((r) => (r.ok ? setDetail(r.data) : setMissing(true)));
    refresh();
    const es = new EventSource(`/api/tasks/${id}/stream`);
    es.addEventListener("saved", (m) => {
      const ev: Ev = JSON.parse((m as MessageEvent).data);
      setEvents((cur) => (cur.some((x) => x.id === ev.id) ? cur : [...cur, ev].sort((a, b) => a.id - b.id)));
      // A saved answer or failure ends that attempt's live text. The "end" event can be lost on a reconnect.
      const att = (ev.payload as any)?.attempt;
      if (att && (ev.type === "message" || ev.type === "task.failed")) {
        setLive((c) => { const n = { ...c }; delete n[att]; return n; });
      }
      if (ev.type !== "task.created") refresh();
    });
    es.addEventListener("live", (m) => { const d = JSON.parse((m as MessageEvent).data); setLive((c) => ({ ...c, [d.attempt]: d.text })); });
    es.addEventListener("delta", (m) => { const d = JSON.parse((m as MessageEvent).data); setLive((c) => ({ ...c, [d.attempt]: (c[d.attempt] ?? "") + d.text })); });
    es.addEventListener("end", (m) => { const d = JSON.parse((m as MessageEvent).data); setLive((c) => { const n = { ...c }; delete n[d.attempt]; return n; }); });
    return () => es.close();
  }, [id]);

  async function decide(inv: Inv, decision: "approve" | "deny") {
    const r = await post(`/api/invocations/${inv.id}/decide`, { decision, args_sha256: inv.args_sha256 });
    setError(r.ok ? "" : r.error ?? "Failed");
  }
  async function cancel() {
    const r = await post(`/api/tasks/${id}/cancel`, {});
    setError(r.ok ? "" : r.error ?? "Failed");
  }
  async function raise(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const r = await post(`/api/tasks/${id}/raise-limit`, { tokens: Number(f.get("tokens")), turns: Number(f.get("turns")) });
    setError(r.ok ? "" : r.error ?? "Failed");
  }
  async function act(path: string, body: unknown = {}) {
    const r = await post(`/api/tasks/${id}/${path}`, body);
    setError(r.ok ? "" : r.error ?? "Failed");
    return r.ok;
  }
  async function answer(e: React.FormEvent<HTMLFormElement>, qid: number) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const r = await post(`/api/questions/${qid}/answer`, { answer: f.get("answer") });
    setError(r.ok ? "" : r.error ?? "Failed");
  }
  async function nudge(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = e.currentTarget;
    const f = new FormData(form);
    if (await act("nudge", { text: f.get("text") })) form.reset();
  }
  const openQuestions = detail?.questions.filter((x) => x.status === "pending") ?? [];
  const st = detail?.task.status ?? "";
  const b = detail?.budget;
  const active = detail && !["completed", "completed_with_errors", "failed", "cancelled"].includes(detail.task.status);
  const pending = detail?.invocations.filter((i) => i.status === "pending") ?? [];

  if (missing) return <Shell active="Tasks"><p>This task does not exist.</p><a className="underline" href="/">Back to tasks</a></Shell>;
  return (
    <Shell active="Tasks">
      <PageHeader title={detail?.task.title ?? "Task"}>
        {detail && <Badge status={detail.task.status} />}
      </PageHeader>
      {detail && <div className="mb-5 space-y-2">
        <ModelPicker format={detail.task.is_decision ? "systemone" : "llm"} value={detail.task.model_profile} inherited={detail.task.is_decision ? "Decision default" : "Agent default"} onApply={async profile => {
          const r = await put(`/api/tasks/${id}/model`, {profile});
          setError(r.ok ? "" : r.error ?? "Could not change model");
          if (r.ok) setDetail(d => d ? {...d, task: {...d.task, model_profile:profile}} : d);
          return r.ok;
        }} />
        <p className="text-xs text-muted-foreground">{detail.task.is_decision ? "Applies to this decision task if retried. Changing a model does not restart a finished task." : "Applies to the main agent at its next model call. Delegates keep their own models. Changing a model does not restart a finished task."}</p>
      </div>}
      {b && (
        <p className="-mt-3 flex flex-wrap items-center gap-2 text-xs text-muted-foreground" aria-label="Usage">
          Usage: {(b.tokens_spent + b.tokens_reserved).toLocaleString()} of {b.tokens.toLocaleString()} tokens · {b.turns_used} of {b.turns} turns{b.estimated ? " · some usage is estimated" : ""}
          {active && st !== "paused" && st !== "budget_exhausted" && <Button variant="outline" size="sm" onClick={() => act("pause")}>Pause</Button>}
          {st === "paused" && <Button variant="outline" size="sm" onClick={() => act("resume")}>Resume</Button>}
          {active && <Button variant="outline" size="sm" onClick={cancel}>Cancel task</Button>}
        </p>
      )}
      {st === "failed" && (
        <section role="region" aria-label="Task failed" className="mt-4 rounded-xl border border-red-300 bg-red-50 p-4 text-sm text-red-950">
          <div className="font-medium">The task failed</div>
          <p className="mt-1">Retry runs it again from its saved conversation. It does not need the model to answer first.</p>
          <div className="mt-3"><Button size="sm" onClick={() => act("retry")}>Retry</Button></div>
        </section>
      )}
      {openQuestions.map((x) => (
        <section key={x.id} role="region" aria-label="Question from the agent" className="mt-4 rounded-xl border border-amber-400 bg-amber-50 p-4 text-sm text-amber-950 ring-2 ring-amber-200">
          <div className="font-medium">Needs input</div>
          <p className="mt-1 whitespace-pre-wrap">{x.question}</p>
          <form onSubmit={(e) => answer(e, x.id)} className="mt-2 flex gap-2">
            <Input name="answer" required aria-label="Your answer" />
            <Button type="submit" size="sm">Send answer</Button>
          </form>
        </section>
      ))}
      {st === "budget_exhausted" && b && (
        <section role="region" aria-label="Budget exhausted" className="mt-4 rounded-xl border border-amber-400 bg-amber-50 p-4 text-sm text-amber-950 ring-2 ring-amber-200">
          <div className="font-medium">Budget exhausted</div>
          <p className="mt-1">The task used its token or turn limit. Raising the limit keeps the spend and resumes the work.</p>
          <form onSubmit={raise} className="mt-2 flex flex-wrap items-end gap-2">
            <Label className="grid gap-1 text-xs">Token limit<Input name="tokens" type="number" required defaultValue={b.tokens * 2} className="w-32" /></Label>
            <Label className="grid gap-1 text-xs">Turn limit<Input name="turns" type="number" required defaultValue={b.turns * 2} className="w-20" /></Label>
            <Button type="submit" size="sm">Raise limit</Button>
            <Button type="button" variant="outline" size="sm" onClick={cancel}>Cancel</Button>
          </form>
        </section>
      )}
      {pending.map((inv) => (
        <section key={inv.id} role="region" aria-label={`Approval needed for ${inv.tool}`} className="mt-4 rounded-xl border border-amber-400 bg-amber-50 p-4 text-sm text-amber-950 ring-2 ring-amber-200">
          <div className="font-medium">Approval needed: {inv.tool}</div>
          <pre className="mt-2 max-h-48 overflow-auto whitespace-pre-wrap rounded-md border border-amber-200 bg-background p-2 font-mono text-xs text-foreground">{inv.args_text}</pre>
          <div className="mt-2 flex gap-2">
            <Button size="sm" onClick={() => decide(inv, "approve")}>Approve this call</Button>
            <Button variant="outline" size="sm" onClick={() => decide(inv, "deny")}>Deny</Button>
          </div>
        </section>
      ))}
      <ErrorText>{error}</ErrorText>
      <ol className="mt-6 space-y-4" aria-label="Timeline">
        {events.map((e) => <Event key={e.id} e={e} argsText={detail?.invocations?.find((i) => i.id === e.payload?.invocation)?.args_text} />)}
        {Object.entries(live).map(([a, text]) => (
          <li key={a} className="rounded-xl border border-blue-200 bg-blue-50 p-3 text-sm" aria-live="polite">
            <div className="mb-1 text-xs text-blue-800">Answering…</div>
            <p className="whitespace-pre-wrap">{text}</p>
          </li>
        ))}
      </ol>
      {st && !detail?.task.is_decision && !["failed", "cancelled", "budget_exhausted"].includes(st) && (
        <form onSubmit={nudge} className="mt-6 flex gap-2">
          <Input name="text" required aria-label="Message to the main agent" placeholder="Message the main agent: inspect, steer or redo" />
          <Button type="submit" variant="outline" size="sm">Send</Button>
        </form>
      )}
      {detail && detail.runs.length > 0 && (
        <section className="mt-8 rounded-xl bg-card p-4 ring-1 ring-foreground/10" aria-label="Runs">
          <h2 className="text-sm font-medium">Runs</h2>
          <ul className="mt-1 text-xs text-muted-foreground">
            {detail.runs.map((r) => (
              <li key={r.id} style={{ marginLeft: r.depth * 16 }}>
                #{r.id} {r.agent} · {r.kind}{r.parent_run_id ? ` of #${r.parent_run_id}` : ""} · {r.status}{r.error ? ` · ${r.error}` : ""}
              </li>
            ))}
          </ul>
          <h2 className="mt-3 text-sm font-medium">Model calls</h2>
          <ul className="mt-1 text-xs text-muted-foreground">
            {detail.attempts.map((a) => (
              <li key={a.id}>#{a.id} run #{a.run_id} · {a.agent} · {a.model} · {a.status}{a.retry_of ? ` · retry of #${a.retry_of}` : ""}{a.usage_estimated ? " · estimated usage" : ""}</li>
            ))}
          </ul>
        </section>
      )}
    </Shell>
  );
}

function Event({ e, argsText }: { e: Ev; argsText?: string }) {
  const box = "rounded-xl border p-3 text-sm whitespace-pre-wrap";
  if (e.type === "task.created") return <li className={`${box} border-border bg-background`}><div className="mb-1 text-xs text-muted-foreground">You</div>{e.payload.input}</li>;
  if (e.type === "tool.requested") return <li className={`${box} border-border bg-muted/50 font-mono text-xs`}>Tool call: {e.payload.tool} {argsText ? argsText.replace(/\s+/g, " ") : JSON.stringify(e.payload.args)} · {e.payload.decision} ({e.payload.source})</li>;
  if (e.type === "approval.decided") return <li className={`${box} border-border bg-muted/50`}>Owner {e.payload.status} {e.payload.tool}</li>;
  if (e.type === "tool.result") return <li className={`${box} border-border bg-muted/50 font-mono text-xs`}>Tool {e.payload.tool} {e.payload.status}{e.payload.error ? `: ${e.payload.error}` : ""}</li>;
  if (e.type === "tool.outcome_unknown") return <li className={`${box} border-amber-300 bg-amber-50 text-xs`}>Outcome unknown: the app stopped while {e.payload.tool} was running. It may have taken effect and was not repeated. Check the result.</li>;
  if (e.type === "tool.repeated") return <li className={`${box} border-border bg-muted/50 text-xs`}>Repeated {e.payload.tool} after a restart with its original key.</li>;
  if (e.type === "message" && !e.payload.text) return null;
  if (e.type === "message") {
    const parsed = parseDecisionOutput(e.payload.text);
    if (parsed) {
      return (
        <li className={`${box} border-green-200 bg-green-50 whitespace-normal`}>
          <div className="mb-2 text-xs text-green-800">Decision result · {e.payload.agent ?? "decision"} · {e.payload.model}</div>
          {parsed.skipped ? (
            <p className="text-sm text-amber-900">Skipped: {String(parsed.reason ?? "no decision model configured")}</p>
          ) : (
            <dl className="grid gap-2 sm:grid-cols-2">
              {Object.entries(parsed.answers).map(([k, ans]: [string, any]) => {
                const primary = ans?.type === "choice"
                  ? String(ans.choice ?? "")
                  : ans?.type === "score"
                    ? String(ans.score ?? "")
                    : ans?.type === "noul" && typeof ans.noul === "number"
                      ? `${(ans.noul * 100).toFixed(1)}%`
                      : JSON.stringify(ans);
                const conf = typeof ans?.confidence === "number" ? `${(ans.confidence * 100).toFixed(0)}% confidence` : "";
                return (
                  <div key={k} className="rounded-md border border-green-200 bg-background p-2.5">
                    <dt className="flex items-center justify-between gap-2 text-xs text-muted-foreground">
                      <span className="font-mono font-medium text-foreground">{k}</span>
                      <span>{ans?.type ?? "answer"}</span>
                    </dt>
                    <dd className="mt-1 flex items-baseline justify-between gap-2">
                      <span className="font-semibold text-foreground">{primary}</span>
                      {conf && <span className="text-xs text-muted-foreground">{conf}</span>}
                    </dd>
                  </div>
                );
              })}
            </dl>
          )}
          <details className="mt-2 text-xs">
            <summary className="cursor-pointer text-muted-foreground">Raw JSON</summary>
            <pre className="mt-1 max-h-60 overflow-auto whitespace-pre-wrap rounded-md bg-background p-2 font-mono text-xs">{e.payload.text}</pre>
          </details>
        </li>
      );
    }
    return <li className={`${box} border-green-200 bg-green-50`}><div className="mb-1 text-xs text-green-800">Answer · {e.payload.agent ?? "main"} · {e.payload.model}</div>{e.payload.text}</li>;
  }
  if (e.type === "decision.skipped") return <li className={`${box} border-amber-200 bg-amber-50 text-xs`}>Helper decision {e.payload.agent} skipped: {e.payload.reason}</li>;
  if (e.type === "question.asked") return <li className={`${box} border-amber-200 bg-amber-50 text-xs`}>Question from the agent: {e.payload.text}</li>;
  if (e.type === "question.answered") return <li className={`${box} border-border bg-muted/50 text-xs`}>You answered the question.</li>;
  if (e.type === "owner.message") return <li className={`${box} border-border bg-background`}><div className="mb-1 text-xs text-muted-foreground">You, to the main agent</div>{e.payload.text}</li>;
  if (e.type === "task.retried") {
    const to = e.payload?.to_revision, from = e.payload?.from_revision;
    const text = to ? `Task retried with the current agent instructions (revision ${to})${from && from !== to ? ` (was ${from})` : ""}.` : "Task retried.";
    return <li className={`${box} border-border bg-muted/50 text-xs`}>{text}</li>;
  }
  if (e.type === "task.paused" || e.type === "task.resumed" || e.type === "task.cancelled") return <li className={`${box} border-border bg-muted/50 text-xs`}>{e.type.replace("task.", "Task ")}.</li>;
  if (e.type === "run.delegated") return <li className={`${box} border-border bg-muted/50 text-xs`}>Delegated to {e.payload.agent} (depth {e.payload.depth})</li>;
  if (e.type === "run.failed") return <li className={`${box} border-amber-200 bg-amber-50 text-xs`}>{e.payload.kind === "followup" ? "Follow-up" : "Delegation"} to {e.payload.agent} failed: {e.payload.error}</li>;
  if (e.type === "followup.started") return <li className={`${box} border-border bg-muted/50 text-xs`}>Follow-up started: {e.payload.agent} (trigger slot {e.payload.slot} of {e.payload.cap})</li>;
  if (e.type === "followup.skipped") return <li className={`${box} border-amber-200 bg-amber-50 text-xs`}>Follow-up for {e.payload.agent} skipped: {e.payload.cause}</li>;
  if (e.type === "attempt.interrupted") return <li className={`${box} border-amber-200 bg-amber-50 text-xs`}>A model call was interrupted and will be retried.</li>;
  if (e.type === "budget.exhausted") return <li className={`${box} border-amber-200 bg-amber-50 text-xs`}>Budget exhausted.</li>;
  if (e.type === "budget.raised") return <li className={`${box} border-border bg-muted/50 text-xs`}>Limit raised to {e.payload.tokens} tokens and {e.payload.turns} turns.</li>;
  if (e.type === "task.failed") return <li role="alert" className={`${box} border-red-200 bg-red-50 text-red-900`}><div className="mb-1 text-xs">Failed</div>{e.payload.error}</li>;
  return null;
}

function parseDecisionOutput(text: unknown): { skipped?: boolean; reason?: string; answers: Record<string, any> } | null {
  if (typeof text !== "string") return null;
  const trimmed = text.trim();
  if (!trimmed.startsWith("{")) return null;
  try {
    const obj = JSON.parse(trimmed);
    if (!obj || typeof obj !== "object" || Array.isArray(obj)) return null;
    if (obj.skipped === true) return { skipped: true, reason: obj.reason, answers: {} };
    if (obj.answers && typeof obj.answers === "object" && !Array.isArray(obj.answers)) {
      return { answers: obj.answers };
    }
    return null;
  } catch {
    return null;
  }
}
