"use client";

import { Bot, Globe, ListChecks, LogOut, Settings as Cog } from "lucide-react";
import SignOut from "./SignOut";
import Wordmark from "./Wordmark";

const nav = [
  { href: "/", label: "Tasks", icon: ListChecks },
  { href: "/definitions/", label: "Agents", icon: Bot },
  { href: "/network/", label: "Network", icon: Globe },
  { href: "/settings/", label: "Settings", icon: Cog },
];

export default function Shell({ active, children }: { active: string; children: React.ReactNode }) {
  return (
    <div className="min-h-screen md:grid md:grid-cols-[16rem_1fr]">
      <nav aria-label="Main" className="flex flex-wrap items-center gap-2 border-b-2 border-border bg-sidebar p-3 md:sticky md:top-0 md:h-screen md:flex-col md:items-stretch md:border-r-2 md:border-b-0 md:p-5">
        <a href="/" className="font-display mr-auto text-2xl leading-none tracking-[-0.035em] uppercase md:mr-0 md:mb-10 md:px-2 md:text-[2.1rem]">
          <Wordmark />
        </a>
        <ul className="flex gap-1 overflow-x-auto md:flex-col md:overflow-visible">
          {nav.map(({ href, label, icon: Icon }) => (
            <li key={href}>
              <a href={href} aria-current={active === label ? "page" : undefined}
                className={`flex items-center gap-2 border-l-[3px] px-3 py-2 text-xs font-bold tracking-[0.06em] uppercase transition-colors ${active === label ? "border-primary bg-primary/10 text-foreground" : "border-transparent text-muted-foreground hover:bg-sidebar-accent hover:text-foreground"}`}>
                <Icon size={17} strokeWidth={2.3} aria-hidden /> {label}
              </a>
            </li>
          ))}
        </ul>
        <SignOut className="flex items-center gap-2 border-l-[3px] border-transparent px-3 py-2 text-xs font-bold tracking-[0.06em] text-muted-foreground uppercase transition-colors hover:bg-sidebar-accent hover:text-foreground">
          <LogOut size={16} aria-hidden /> Sign out
        </SignOut>
      </nav>
      <main className="mx-auto w-full max-w-5xl p-4 sm:p-6 md:p-10 lg:p-14">{children}</main>
    </div>
  );
}
