"use client";

import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Dialog } from "@base-ui/react/dialog";
import { Check, ChevronDown, Search, X } from "lucide-react";
import { Button, ErrorText } from "./ui";
import { cn } from "./utils";

export type ModelOption = { value: string; model: string; provider: string };

export default function ModelDialog({ open, onOpenChange, label, value, items, onSelect, loading = false, busy = false, error, children, triggerClassName }: {
  open: boolean; onOpenChange: (open: boolean) => void; label: string; value: string;
  items: ModelOption[]; onSelect: (value: string) => void; loading?: boolean; busy?: boolean;
  error?: string; children?: ReactNode; triggerClassName?: string;
}) {
  const [query, setQuery] = useState("");
  const [active, setActive] = useState(0);
  const input = useRef<HTMLInputElement>(null);
  const list = useRef<HTMLDivElement>(null);
  const id = useId();
  const words = query.trim().toLowerCase().split(/\s+/).filter(Boolean);
  const results = items.filter(item => words.every(word => `${item.model} ${item.provider}`.toLowerCase().includes(word)));
  const index = Math.min(active, results.length - 1);
  useEffect(() => { if (open) { setQuery(""); setActive(0); } }, [open]);
  useEffect(() => { list.current?.querySelector('[data-active="true"]')?.scrollIntoView({block:"nearest"}); }, [index, query]);

  return <Dialog.Root open={open} onOpenChange={onOpenChange}>
    <Dialog.Trigger render={<Button type="button" variant="outline" size="sm" disabled={busy} className={cn("max-w-full normal-case tracking-normal", triggerClassName)} />} aria-label={`Select model: ${label}`}>
      <span className="truncate">{busy ? "Saving…" : label}</span><ChevronDown className="size-3.5" aria-hidden />
    </Dialog.Trigger>
    <Dialog.Portal>
      <Dialog.Backdrop className="fixed inset-0 z-50 bg-black/50 backdrop-blur-sm" />
      <Dialog.Popup initialFocus={input} className="fixed top-1/2 left-1/2 z-50 flex max-h-[calc(100dvh-2rem)] w-[min(42rem,calc(100vw-2rem))] -translate-x-1/2 -translate-y-1/2 flex-col overflow-hidden rounded-xl border border-border bg-card text-foreground shadow-2xl outline-none">
        <Dialog.Title className="sr-only">Select model</Dialog.Title>
        <Dialog.Description className="sr-only">Search models and providers. Use the arrow keys to navigate and Enter to select.</Dialog.Description>
        <div className="flex shrink-0 items-center gap-3 border-b border-border px-5 py-4">
          <Search className="size-5 shrink-0 text-muted-foreground" aria-hidden />
          <input ref={input} role="combobox" aria-label="Search models and providers" aria-autocomplete="list" aria-expanded={true} aria-controls={`${id}-list`} aria-activedescendant={index >= 0 ? `${id}-${index}` : undefined}
            value={query} disabled={busy} onChange={e => { setQuery(e.target.value); setActive(0); }} placeholder="Search models and providers…"
            className="min-w-0 flex-1 bg-transparent py-1 text-base outline-none placeholder:text-muted-foreground"
            onKeyDown={e => {
              if (e.nativeEvent.isComposing) return;
              if (e.key === "ArrowDown" || e.key === "ArrowUp") {
                e.preventDefault(); if (results.length) setActive((index + (e.key === "ArrowDown" ? 1 : -1) + results.length) % results.length);
              } else if (e.key === "Enter") { e.preventDefault(); if (!busy && index >= 0) onSelect(results[index].value); }
            }} />
          <Dialog.Close render={<Button type="button" variant="ghost" size="icon-lg" className="-mr-2 md:size-8" />} aria-label="Close model selector"><X className="size-4" /></Dialog.Close>
        </div>
        <div className="min-h-0 overflow-y-auto">
          <div className="flex items-center justify-between px-5 pt-4 pb-2 text-xs text-muted-foreground"><span>Models</span><span role="status">{loading ? "Loading…" : `${results.length} available`}</span></div>
          <div ref={list} id={`${id}-list`} role="listbox" aria-label="Models" aria-busy={loading} className="max-h-[45dvh] overflow-y-auto px-2 pb-2">
            {results.map((item,i) => <div key={item.value} id={`${id}-${i}`} role="option" aria-selected={item.value === value} aria-disabled={busy} data-active={i === index} onMouseMove={() => setActive(i)} onMouseDown={e => e.preventDefault()} onClick={() => { if (!busy) onSelect(item.value); }}
              className={`flex cursor-pointer items-center gap-3 rounded-lg px-3 py-3 outline-none ${i === index ? "bg-muted" : "hover:bg-muted/60"} ${busy ? "opacity-50" : ""}`}>
              <span aria-hidden className="flex size-10 shrink-0 items-center justify-center rounded-lg border border-border bg-background text-sm font-semibold">{item.provider.slice(0,2).toUpperCase()}</span>
              <span className="min-w-0 flex-1"><span className="block break-all text-sm font-medium">{item.model}</span><span className="mt-0.5 block text-xs text-muted-foreground">{item.provider}</span></span>
              {item.value === value && <Check className="size-4 shrink-0" aria-hidden />}
            </div>)}
            {!results.length && <p className="px-3 py-8 text-center text-sm text-muted-foreground">{loading ? "Loading models…" : "No matching models"}</p>}
          </div>
          {error && <div className="px-5"><ErrorText>{error}</ErrorText></div>}
          {children && <div className="border-t border-border px-5 py-3">{children}</div>}
        </div>
        <div className="hidden shrink-0 flex-wrap gap-4 border-t border-border px-5 py-3 text-xs text-muted-foreground pointer-fine:flex"><span>↑ ↓ Navigate</span><span>↵ Select</span><span>Esc Close</span></div>
      </Dialog.Popup>
    </Dialog.Portal>
  </Dialog.Root>;
}
