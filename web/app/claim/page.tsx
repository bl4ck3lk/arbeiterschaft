import AuthForm from "../../lib/AuthForm";

export default function Claim() {
  return <AuthForm title="Create your account" endpoint="/api/claim" withToken setup submit="Create account"
    hint="Choose a password of at least 12 characters. You will use it to sign in to this installation."
    links={[{ href: "/login/", label: "Sign in" }]} />;
}
