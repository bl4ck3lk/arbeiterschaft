import AuthForm from "../../lib/AuthForm";

export default function Recover() {
  return <AuthForm title="Reset password" endpoint="/api/reset" withToken submit="Reset password"
    hint="Run `docker compose exec app /arbeiter token reset` on the Docker host. The token works once for 15 minutes. A reset signs out every session."
    links={[{ href: "/login/", label: "Sign in" }]} />;
}
