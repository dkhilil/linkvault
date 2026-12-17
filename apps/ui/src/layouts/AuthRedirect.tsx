import { ReactNode, useEffect, useState } from "react";
import { useLocation, useNavigate } from "react-router";
import { useSession } from "@linkwarden/router/session";
import useInitialData from "@/hooks/useInitialData";
import useTheme from "@/hooks/useTheme";

interface Props {
  children: ReactNode;
}

export default function AuthRedirect({ children }: Props) {
  const { pathname } = useLocation();
  const navigate = useNavigate();
  const { status } = useSession();
  const [shouldRenderChildren, setShouldRenderChildren] = useState(false);

  useInitialData();
  useTheme();

  useEffect(() => {
    const isLoggedIn = status === "authenticated";
    const isUnauthenticated = status === "unauthenticated";
    const isPublicPage = pathname.startsWith("/public");

    // There are better ways of doing this... but this one works for now
    const routes = [
      { path: "/login", isProtected: false },
      { path: "/register", isProtected: false },
      { path: "/forgot", isProtected: false },
      { path: "/auth/reset-password", isProtected: false },
      { path: "/", isProtected: false },
      { path: "/dashboard", isProtected: true },
      { path: "/settings", isProtected: true },
      { path: "/collections", isProtected: true },
      { path: "/links", isProtected: true },
      { path: "/tags", isProtected: true },
      { path: "/preserved", isProtected: true },
      { path: "/admin", isProtected: true },
      { path: "/search", isProtected: true },
      { path: "/chat", isProtected: true },
      { path: "/share", isProtected: true },
    ];

    if (isPublicPage) {
      setShouldRenderChildren(true);
    } else {
      if (
        isLoggedIn &&
        !routes.some((e) => pathname.startsWith(e.path) && e.isProtected)
      ) {
        redirectTo("/dashboard");
      } else if (
        isUnauthenticated &&
        routes.some((e) => pathname.startsWith(e.path) && e.isProtected)
      ) {
        redirectTo("/login");
      } else {
        setShouldRenderChildren(true);
      }
    }
  }, [status, pathname]);

  async function redirectTo(destination: string) {
    await navigate(destination);
    setShouldRenderChildren(true);
  }

  if (status !== "loading" && shouldRenderChildren) {
    return <>{children}</>;
  } else {
    return <></>;
  }
}
