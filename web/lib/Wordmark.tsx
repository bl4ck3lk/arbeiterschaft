import { cn } from "./utils";

export default function Wordmark({ className }: { className?: string }) {
  return (
    <span className={cn("inline-block", className)}>
      <span className="sr-only">Arbeiterschaft</span>
      <span aria-hidden="true">
        <span className="text-primary">A</span>RBE<span className="text-primary">I</span>TERSCHAFT
      </span>
    </span>
  );
}
