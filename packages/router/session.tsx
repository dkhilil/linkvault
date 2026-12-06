import { useQuery, useQueryClient } from "@tanstack/react-query";

// Browser session for the web app, backed by the NextAuth endpoints under
// /api/v1/auth: the session cookie is HTTP-only, so the session itself is read
// from the server and sign-in/out go through NextAuth's CSRF-protected forms.
const AUTH_BASE = "/api/v1/auth";
const SESSION_KEY = ["session"];

export type Session = {
  user: { id: number };
  expires: string;
};

export type SessionStatus = "loading" | "authenticated" | "unauthenticated";

export type SignInResult = {
  ok: boolean;
  status: number;
  error: string | null;
};

export type SignInCredentials = {
  username: string;
  password: string;
  code?: string;
};

async function fetchSession(): Promise<Session | null> {
  const response = await fetch(`${AUTH_BASE}/session`);
  const data = await response.json();
  // NextAuth answers with an empty object when nobody is signed in.
  return data?.user ? (data as Session) : null;
}

async function postAuthForm(path: string, fields: Record<string, string>) {
  const { csrfToken } = await (await fetch(`${AUTH_BASE}/csrf`)).json();

  return fetch(`${AUTH_BASE}/${path}`, {
    method: "POST",
    headers: { "Content-Type": "application/x-www-form-urlencoded" },
    body: new URLSearchParams({
      ...fields,
      csrfToken,
      callbackUrl: window.location.href,
      json: "true",
    }),
  });
}

export function useSession(): {
  data: Session | null;
  status: SessionStatus;
} {
  const { data, isPending } = useQuery({
    queryKey: SESSION_KEY,
    queryFn: fetchSession,
    staleTime: Infinity,
  });

  if (isPending) return { data: null, status: "loading" };
  return data
    ? { data, status: "authenticated" }
    : { data: null, status: "unauthenticated" };
}

export function useSignIn() {
  const queryClient = useQueryClient();

  return async (credentials: SignInCredentials): Promise<SignInResult> => {
    const fields: Record<string, string> = {
      username: credentials.username,
      password: credentials.password,
    };
    if (credentials.code) fields.code = credentials.code;

    const response = await postAuthForm("callback/credentials", fields);
    const { url } = await response.json();
    // NextAuth reports a failed sign-in as an error parameter on the redirect URL.
    const error = new URL(url, window.location.origin).searchParams.get(
      "error"
    );

    if (response.ok && !error)
      await queryClient.invalidateQueries({ queryKey: SESSION_KEY });

    return { ok: response.ok && !error, status: response.status, error };
  };
}

export async function signOut() {
  await postAuthForm("signout", {});
  // A full page load drops every cached query that belonged to the old session.
  window.location.assign("/login");
}
