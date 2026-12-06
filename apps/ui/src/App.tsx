import { useEffect } from "react";
import { Outlet } from "react-router";
import toast, { Toaster, ToastBar } from "react-hot-toast";
import { useUser } from "@linkwarden/router/user";
import AuthRedirect from "@/layouts/AuthRedirect";
import Analytics from "@/components/Analytics";
import i18n, { matchLanguage } from "@/lib/client/i18n";
import { isPWA } from "@/lib/utils";

// Root of every route: session-aware redirects, toasts, analytics and the
// signed-in user's language.
export default function App() {
  const { data: user } = useUser();

  useEffect(() => {
    if (isPWA()) {
      const meta = document.createElement("meta");
      meta.name = "viewport";
      meta.content = "width=device-width, initial-scale=1, maximum-scale=1";
      document.head.appendChild(meta);
    }
  }, []);

  useEffect(() => {
    if (user?.locale) i18n.changeLanguage(matchLanguage([user.locale]));
  }, [user?.locale]);

  return (
    <>
      <Analytics />
      <AuthRedirect>
        <Toaster
          position="top-center"
          reverseOrder={false}
          toastOptions={{
            className:
              "border border-sky-100 dark:border-neutral-700 dark:bg-neutral-800 dark:text-white",
          }}
        >
          {(t) => (
            <ToastBar toast={t}>
              {({ icon, message }) => (
                <div
                  className="flex flex-row"
                  data-testid="toast-message-container"
                  data-type={t.type}
                >
                  {icon}
                  <span data-testid="toast-message">{message}</span>
                  {t.type !== "loading" && (
                    <div
                      data-testid="close-toast-button"
                      onClick={() => toast.dismiss(t.id)}
                    ></div>
                  )}
                </div>
              )}
            </ToastBar>
          )}
        </Toaster>
        <Outlet />
      </AuthRedirect>
    </>
  );
}
