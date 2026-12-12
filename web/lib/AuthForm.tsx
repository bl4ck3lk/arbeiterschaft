"use client";

import { useEffect, useState } from "react";
import { post } from "./api";
import { Button, ErrorText, Input, Label } from "./ui";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import Wordmark from "./Wordmark";

type Props = {
  title: string;
  endpoint: string;
  withToken?: boolean;
  withPassword?: boolean;
  submit: string;
  hint?: string;
  links?: { href: string; label: string }[];
  setup?: boolean;
};

export default function AuthForm({ title, endpoint, withToken, withPassword = true, submit, hint, links, setup }: Props) {
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  const [claimToken, setClaimToken] = useState("");
  useEffect(() => {
    if (!setup) return;
    const token = new URLSearchParams(location.hash.slice(1)).get("token");
    if (token) {
      setClaimToken(token);
      history.replaceState(null, "", location.pathname);
    }
  }, [setup]);

  async function onSubmit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault();
    const f = new FormData(e.currentTarget);
    setBusy(true);
    setError("");
    const res = await post(endpoint, { token: claimToken || f.get("token") || "", password: f.get("password") ?? "" });
    if (res.ok) location.assign(setup ? "/setup/" : "/");
    else {
      setError(res.error ?? "Failed");
      setBusy(false);
    }
  }

  return (
    <main className="relative isolate mx-auto flex min-h-screen max-w-5xl items-center overflow-hidden p-5 md:p-10">
      <div aria-hidden="true" className="absolute -left-48 top-1/2 -z-10 size-[34rem] -translate-y-1/2 rounded-full bg-primary" />
      <div aria-hidden="true" className="absolute inset-y-0 left-16 -z-10 w-1 rotate-[24deg] bg-foreground md:left-1/4" />
      <div className="mr-auto hidden max-w-sm self-start pt-8 md:block">
        <a href="/" className="font-display text-6xl leading-[0.82] tracking-[-0.04em] uppercase"><Wordmark /></a>
        <p className="mt-5 max-w-xs text-xs font-bold tracking-[0.12em] uppercase">AI workforce</p>
      </div>
      <Card className="ml-auto w-full max-w-sm">
        <CardHeader>
          <p className="text-[0.62rem] font-bold tracking-[0.14em] text-muted-foreground uppercase">{setup ? "Step 1 of 3 · Create your account" : "Owner access"}</p>
          <CardTitle><h1 className="font-display text-4xl leading-none tracking-[-0.02em] uppercase">{title}</h1></CardTitle>
          {hint && <CardDescription>{hint}</CardDescription>}
        </CardHeader>
        <CardContent>
          <form onSubmit={onSubmit} className="space-y-4">
            {withToken && !claimToken && (
              <div className="space-y-1.5">
                {setup && <p className="text-sm text-muted-foreground">Run ./start to open a setup link automatically. If you already have a claim token, paste it below.</p>}
                <Label htmlFor="token">Token</Label>
                <Input id="token" name="token" required autoComplete="off" className="font-mono" />
              </div>
            )}
            {withPassword && (
              <div className="space-y-1.5">
                <Label htmlFor="password">Password</Label>
                <Input id="password" name="password" type="password" required minLength={withToken ? 12 : 1}
                  autoComplete={withToken ? "new-password" : "current-password"} />
              </div>
            )}
            <ErrorText>{error}</ErrorText>
            {setup && error.includes("token") && <p className="text-sm">Run ./start again to get a fresh setup link.</p>}
            <Button type="submit" disabled={busy} className="w-full">{submit}</Button>
          </form>
          <p className="mt-4 flex gap-4 text-sm">
            {links?.map((l) => (<a key={l.href} href={l.href} className="underline underline-offset-4">{l.label}</a>))}
          </p>
        </CardContent>
      </Card>
    </main>
  );
}
