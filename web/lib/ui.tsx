import * as React from "react";
import { AlertCircle } from "lucide-react";
import { Alert } from "@/components/ui/alert";
import { Badge as UiBadge } from "@/components/ui/badge";
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card";
import { cn } from "@/lib/utils";

export { Button } from "@/components/ui/button";
export { Input } from "@/components/ui/input";
export { Textarea } from "@/components/ui/textarea";
export { Label } from "@/components/ui/label";

// A native <select> with the look of Input. Native keeps keyboard, mobile and screen-reader behavior.
export function NativeSelect({ className, ...props }: React.ComponentProps<"select">) {
  return (
    <select
      className={cn(
        "h-10 w-full rounded-sm border border-input bg-card px-3 text-sm font-medium outline-none transition-[border-color,box-shadow] focus-visible:border-ring focus-visible:ring-[3px] focus-visible:ring-ring/25 disabled:cursor-not-allowed disabled:bg-muted disabled:opacity-60",
        className,
      )}
      {...props}
    />
  );
}

const tone: Record<string, string> = {
  running: "bg-accent text-accent-foreground",
  completed: "bg-success text-success-foreground",
  failed: "bg-destructive text-primary-foreground",
  budget_exhausted: "bg-warning text-warning-foreground",
  completed_with_errors: "bg-warning text-warning-foreground",
  needs_input: "bg-primary text-primary-foreground",
  paused: "bg-secondary text-secondary-foreground",
  cancelled: "bg-secondary text-secondary-foreground",
};
const labels: Record<string, string> = { needs_input: "Needs input", budget_exhausted: "Budget exhausted", completed_with_errors: "Completed with errors" };

export function Badge({ status }: { status: string }) {
  return <UiBadge variant="secondary" className={tone[status] ?? ""}>{labels[status] ?? status}</UiBadge>;
}

export function Pill({ children, className }: { children: React.ReactNode; className?: string }) {
  return <UiBadge variant="secondary" className={cn("bg-primary text-primary-foreground", className)}>{children}</UiBadge>;
}

export function ErrorText({ children }: { children?: string }) {
  return children ? (
    <Alert variant="destructive" className="my-2"><AlertCircle aria-hidden />{children}</Alert>
  ) : null;
}

export function PageHeader({ title, children }: { title: React.ReactNode; children?: React.ReactNode }) {
  return (
    <header className="industrial-rule mb-10 flex flex-wrap items-end justify-between gap-3">
      <h1 className="font-display max-w-3xl text-4xl leading-[0.92] tracking-[-0.025em] uppercase sm:text-5xl">{title}</h1>
      {children}
    </header>
  );
}

// A titled card. The heading names the region, so assistive technology and tests can find it by name.
export function Section({ id, title, description, children, className }: {
  id: string; title: string; description?: React.ReactNode; children: React.ReactNode; className?: string;
}) {
  return (
    <section aria-labelledby={id} className={cn("mb-8", className)}>
      <Card>
        <CardHeader>
          <CardTitle><h2 id={id}>{title}</h2></CardTitle>
          {description && <CardDescription>{description}</CardDescription>}
        </CardHeader>
        <CardContent className="space-y-3">{children}</CardContent>
      </Card>
    </section>
  );
}
