// Same-origin JSON helpers. The browser adds the Origin header on non-GET requests.
export type Result<T = unknown> = { ok: boolean; status: number; data: T; error?: string };

export async function send<T = any>(method: string, path: string, body?: unknown): Promise<Result<T>> {
  let res: Response;
  try {
    res = await fetch(path, {
      method,
      headers: body === undefined ? {} : { "Content-Type": "application/json" },
      credentials: "same-origin",
      body: body === undefined ? undefined : JSON.stringify(body),
    });
  } catch {
    return { ok: false, status: 0, data: {} as T, error: "Cannot reach the server. Check your connection and try again." };
  }
  const data = await res.json().catch(() => ({}));
  if (res.status === 401 && !path.startsWith("/api/login")) {
    if (!location.pathname.startsWith("/login")) location.assign("/login/");
  }
  return { ok: res.ok, status: res.status, data, error: res.ok ? undefined : (data as any).error ?? `Request failed (${res.status})` };
}

export const get = <T = any>(p: string) => send<T>("GET", p);
export const post = (p: string, b: unknown = {}) => send("POST", p, b);
export const put = (p: string, b: unknown) => send("PUT", p, b);
export const del = (p: string) => send("DELETE", p);
