"use client";

import { useEffect, useState } from "react";
import Shell from "../../lib/Shell";
import { get, post } from "../../lib/api";
import { Button, ErrorText, Input, NativeSelect, PageHeader, Pill, Section } from "../../lib/ui";

type Def = { kind: string; name: string; description: string; is_decision?: boolean; resource_count?: number; revision: number; author: string };

export default function Definitions() {
  const [list, setList] = useState<Def[] | null>(null);
  const [error, setError] = useState("");
  useEffect(() => { get<Def[]>("/api/definitions").then((r) => r.ok && setList(r.data)); }, []);

  async function create(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    const selected = String(f.get("kind")), name = String(f.get("name"));
    const kind = selected === "decision" ? "agent" : selected;
    const body = selected === "decision"
      ? `---
description: Single-pass structured decision
questions:
  route:
    type: choice
    instructions: Choose the best category for this input.
    criteria:
      general: General request
      urgent: Time-sensitive or blocking issue
  needs_review:
    type: noul
    instructions: Should a human review this item?
---
Evaluate the input state.`
      : kind === "agent"
        ? "---\ndescription: \n---\nDescribe what this agent does."
        : "---\ndescription: \n---\nDescribe the procedure.";
    const r = await post(`/api/definitions/${kind}`, { name, body });
    if (r.ok) location.assign(`/definitions/edit/?kind=${kind}&name=${encodeURIComponent(name)}`);
    else setError(((r.data as any).problems ?? [r.error]).join("; "));
  }

  const section = (kind: string, title: string) => (
    <Section id={`h-${kind}`} title={title}>
      <ul className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-background">
        {list === null && <li className="p-3 text-sm text-muted-foreground">Loading…</li>}
        {list?.some((d) => d.kind === kind) === false && <li className="p-3 text-sm text-muted-foreground">None yet.</li>}
        {list?.filter((d) => d.kind === kind).map((d) => (
          <li key={d.name}>
            <a href={`/definitions/edit/?kind=${d.kind}&name=${encodeURIComponent(d.name)}`} className="flex justify-between p-3 text-sm hover:bg-muted/50">
              <span className="flex items-center gap-2"><span className="font-medium">{d.name}</span>{d.is_decision && <Pill>Decision</Pill>}{d.kind === "skill" && (d.resource_count ?? 0) > 0 && <Pill>{d.resource_count} {d.resource_count === 1 ? "file" : "files"}</Pill>} <span className="text-muted-foreground">{d.description}</span></span>
              <span className="text-muted-foreground">r{d.revision} · {d.author}</span>
            </a>
          </li>
        ))}
      </ul>
    </Section>
  );

  return (
    <Shell active="Agents">
      <PageHeader title="Agents and skills" />
      {section("agent", "Agents")}
      {section("skill", "Skills")}
      <Section id="new-h" title="New agent or skill">
      <form onSubmit={create} className="flex flex-wrap gap-2">
        <NativeSelect name="kind" aria-label="Kind" className="w-40"><option value="agent">Agent</option><option value="decision">Decision agent</option><option value="skill">Skill</option></NativeSelect>
        <Input name="name" required pattern="[a-z][a-z0-9_-]{0,39}" title="lowercase letters, digits, - and _" placeholder="new-name" aria-label="Name" className="w-48" />
        <Button type="submit">Create</Button>
      </form>
      <ErrorText>{error}</ErrorText>
      </Section>
    </Shell>
  );
}
