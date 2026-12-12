"use client";

import ModelDialog from "../../lib/ModelDialog";
import { useEffect, useState } from "react";
import { get, post } from "../../lib/api";
import { Button, ErrorText, Input, Label, NativeSelect } from "../../lib/ui";

type Env = { name: string; available: boolean };

export default function ProviderSetup({ onSaved }: { onSaved: () => void }) {
  const [provider, setProvider] = useState("openrouter");
  const [customFormat, setCustomFormat] = useState("openai");
  const [name, setName] = useState("OpenRouter");
  const [source, setSource] = useState("saved");
  const [envs, setEnvs] = useState<Env[]>([]);
  const [models, setModels] = useState<string[]>([]);
  const [modelOpen, setModelOpen] = useState(false);
  const [model, setModel] = useState("");
  const [pending, setPending] = useState<"models" | "save" | null>(null);
  const busy = pending !== null;
  const [error, setError] = useState("");
  const [success, setSuccess] = useState("");
  const isDecision = provider === "custom" && customFormat === "systemone";
  useEffect(() => { get<Env[]>("/api/provider-key-envs").then(r => { if (r.ok) setEnvs(r.data); else setError(r.error ?? "Could not load environment variables"); }); }, []);

  async function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const form = e.currentTarget;
    const f = new FormData(form);
    const action = (e.nativeEvent as SubmitEvent).submitter?.getAttribute("value") ?? "save";
    setPending(action === "models" ? "models" : "save"); setError(""); setSuccess("");
    const apiFormat = provider === "custom" ? customFormat : "openai";
    try {
      const r = await post("/api/provider-setup", {
        action, name: f.get("name"), model: f.get("model"),
        api_format: apiFormat,
        base_url: provider === "openrouter" ? "https://openrouter.ai/api" : f.get("base_url"),
        ...(source === "env" ? { key_env: f.get("key_env") } : { key: f.get("key") }),
      });
      if (!r.ok) { setError(r.error ?? "Setup failed"); return; }
      if (action === "models") { setModels(r.data.models); if (!r.data.models.length) setError("No models found. Enter the exact model ID."); return; }
      if (!r.data.ok) { setError(r.data.error ?? (apiFormat === "systemone" ? "Decision test failed. Nothing was saved." : "Tool-call test failed. Nothing was saved.")); return; }
      form.reset(); setModels([]); setModel("");
      setSuccess(apiFormat === "systemone"
        ? "Connection and decision model saved. The first configured decision model becomes the default decision model."
        : "Connection and model saved. The first configured model becomes the app default.");
      onSaved();
    } catch { setError("Could not reach the app. Check Settings before retrying in case the save completed."); }
    finally { setPending(null); }
  }

  return <form onSubmit={submit} className="mt-2 max-w-3xl">
    <fieldset disabled={busy} className="min-w-0 space-y-5 [&_input]:h-11 [&_select]:h-11 [&_select]:min-w-0 [&_select]:text-base md:[&_select]:text-sm">
      <div className="grid items-start gap-x-4 gap-y-3 lg:grid-cols-2">
        <div className="grid min-w-0 gap-1.5"><Label htmlFor="provider-kind">Provider</Label><NativeSelect id="provider-kind" value={provider} onChange={e => { setProvider(e.target.value); setModels([]); }}><option value="openrouter">OpenRouter</option><option value="custom">Custom provider</option></NativeSelect></div>
        <Label className="grid min-w-0 gap-1.5">Name<Input name="name" required value={name} onChange={e => setName(e.target.value)} maxLength={60} /></Label>
        {provider === "custom" && <>
          <div className="grid min-w-0 gap-1.5"><Label htmlFor="provider-format">API format</Label><NativeSelect id="provider-format" name="format" value={customFormat} onChange={e => { setCustomFormat(e.target.value); setModels([]); }}><option value="openai">OpenAI Chat Completions</option><option value="anthropic">Anthropic Messages</option><option value="systemone">System One Decisions</option></NativeSelect></div>
          <Label className="grid min-w-0 gap-1.5">Base URL (without /v1)<Input name="base_url" required type="url" /></Label>
        </>}
        <div className="grid min-w-0 gap-1.5"><Label htmlFor="provider-source">Credential source</Label><NativeSelect id="provider-source" value={source} onChange={e => setSource(e.target.value)}><option value="saved">Save an encrypted API key</option><option value="env">Environment variable</option></NativeSelect></div>
        {source === "saved" ? <Label className="grid min-w-0 gap-1.5">API key<Input name="key" type="password" autoComplete="off" required={provider === "openrouter"} /></Label> : <div className="grid min-w-0 gap-1.5"><Label htmlFor="provider-env">Environment variable</Label><NativeSelect id="provider-env" name="key_env" required defaultValue="" aria-describedby="provider-env-help"><option value="" disabled>Choose a variable</option>{envs.map(v => <option key={v.name} value={v.name} disabled={!v.available}>{v.name}{v.available ? "" : " — Not set"}</option>)}</NativeSelect></div>}
        {source === "env" && <p id="provider-env-help" className="max-w-prose text-sm text-muted-foreground lg:col-span-2">Only variables listed in <code className="inline-block max-w-full break-all">APP_PROVIDER_KEY_ENVS</code> appear here. Pass the variable into the app container and recreate it after changing the value.</p>}
      </div>

      <div className="space-y-2 border-t border-border pt-4">
        <div className={`grid items-end gap-2 ${models.length ? "lg:grid-cols-[minmax(0,1fr)_auto_auto]" : "lg:grid-cols-[minmax(0,1fr)_auto]"}`}>
          <Label className="grid min-w-0 gap-1.5">Model ID<Input name="model" value={model} onChange={e => setModel(e.target.value)} placeholder={isDecision ? "e.g. typesafe/jev-1.14" : "Enter an exact model ID"} aria-describedby={provider === "openrouter" || isDecision ? "provider-model-help" : undefined} /></Label>
          {models.length > 0 && <ModelDialog open={modelOpen} onOpenChange={setModelOpen} label="Browse models" value={model} busy={busy} triggerClassName="h-11 w-full px-4 text-xs uppercase tracking-wide lg:w-auto"
            items={models.map(m => ({value:m,model:m,provider:provider === "openrouter" ? "OpenRouter" : "Custom provider"}))}
            onSelect={m => { setModel(m); setModelOpen(false); }} />}
          <Button type="submit" name="action" value="models" size="lg" variant="outline">{pending === "models" ? "Finding models…" : models.length ? "Refresh models" : "Find models"}</Button>
        </div>
        {isDecision
          ? <p id="provider-model-help" className="text-sm text-muted-foreground">System One models (such as <code>typesafe/jev-1.14</code>) evaluate typed choice, score and noul questions in a single pass.</p>
          : provider === "openrouter" && <p id="provider-model-help" className="text-sm text-muted-foreground">OpenRouter suggestions support tool calls. The same OpenRouter connection also works for System One decision models (such as <code>typesafe/jev-1.14</code>) under Default decision model without adding a second provider.</p>}
      </div>

      <div className="flex flex-col gap-3 border-t border-border pt-4 lg:flex-row-reverse lg:items-center lg:justify-end">
        <p id="provider-save-help" className="max-w-prose text-sm text-muted-foreground">Testing sends a small model request that may incur a charge. A failed test saves nothing.</p>
        <Button type="submit" name="action" value="save" size="lg" aria-describedby="provider-save-help">{pending === "save" ? "Testing…" : "Test and save"}</Button>
      </div>
    </fieldset>
    <ErrorText>{error}</ErrorText>
    <p role="status" className="mt-3 text-sm empty:mt-0">{success}</p>
    <p role="status" className="sr-only">{models.length > 0 ? `${models.length} models found. Select Browse models to search.` : ""}</p>
  </form>;
}
