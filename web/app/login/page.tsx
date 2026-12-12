"use client";

import { useEffect, useState } from "react";
import AuthForm from "../../lib/AuthForm";
import { get } from "../../lib/api";

export default function Login() {
  const [claimed, setClaimed] = useState(true); // hide the claim link until the server says it is open
  useEffect(() => { get("/api/state").then((r) => r.ok && setClaimed((r.data as any).claimed)); }, []);
  const links = [{ href: "/recover/", label: "Forgot password" }, ...(claimed ? [] : [{ href: "/claim/", label: "Claim this app" }])];
  return <AuthForm title="Sign in" endpoint="/api/login" submit="Sign in" links={links} />;
}
