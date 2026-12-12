"use client";

import { useState } from "react";
import { post } from "./api";

export default function SignOut({ className, children }: { className?: string; children?: React.ReactNode }) {
  const [error, setError] = useState("");
  return (
    <div className="ml-auto md:mt-auto md:ml-0">
      <button
        className={className ?? "text-sm underline"}
        onClick={async () => {
          // Leave only when the server ended the session. Otherwise the user would look signed out while still signed in.
          const r = await post("/api/logout");
          if (r.ok) location.assign("/login/");
          else setError(r.error ?? "Sign-out failed. Try again.");
        }}
      >
        {children ?? "Sign out"}
      </button>
      {error && <p role="alert" className="px-2 text-sm text-destructive">{error}</p>}
    </div>
  );
}
