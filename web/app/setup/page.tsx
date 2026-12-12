"use client";

import { useEffect, useState } from "react";
import ProviderSetup from "../settings/ProviderSetup";
import Shell from "../../lib/Shell";
import { get } from "../../lib/api";
import { ErrorText, PageHeader } from "../../lib/ui";

export default function Setup() {
  const [ready, setReady] = useState<boolean | null>(null);
  const [error, setError] = useState("");
  useEffect(() => {
    get<{ default_profile: string }>("/api/settings").then(r => {
      if (r.ok) setReady(Boolean(r.data.default_profile));
      else setError(r.error ?? "Could not load setup. Reload this page to try again.");
    });
  }, []);
  return <Shell active="Settings">
    <PageHeader title="Set up your app" />
    <ol aria-label="Setup progress" className="mb-6 flex flex-wrap gap-4 text-sm">
      <li>✓ Account created</li>
      <li aria-current={!ready ? "step" : undefined}>{ready ? "✓" : "2."} Connect your AI provider</li>
      <li aria-current={ready ? "step" : undefined}>3. Start your first task</li>
    </ol>
    <ErrorText>{error}</ErrorText>
    {ready === null && !error && <p>Loading setup…</p>}
    {ready === false && <section className="rounded-xl bg-card p-5 ring-1 ring-foreground/10">
      <h2 className="text-xl font-semibold">Connect your AI provider</h2>
      <p className="mt-2 text-sm">The app uses your provider account to answer tasks. Add an API key and choose a model. Your provider bills you for model use.</p>
      <ProviderSetup onSaved={() => setReady(true)} />
    </section>}
    {ready && <section className="rounded-xl bg-card p-5 ring-1 ring-foreground/10">
      <h2 className="text-xl font-semibold">You are ready to start</h2>
      <p className="my-3 text-sm">Describe what you want done. For a first task, try “Help me plan my week.” You can set a token and turn limit before you start.</p>
      <a href="/" className="font-semibold underline underline-offset-4">Start your first task →</a>
    </section>}
  </Shell>;
}
