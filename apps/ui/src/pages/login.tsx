import { Button } from "@/components/ui/button";
import TextInput from "@/components/TextInput";
import CenteredForm from "@/components/CenteredForm";
import { useSignIn } from "@linkwarden/router/session";
import { Link } from "react-router";
import { useState, FormEvent } from "react";
import { toast } from "react-hot-toast";
import { useTranslation } from "react-i18next";
import { useConfig } from "@linkwarden/router/config";
import VerifyEmailCodeForm from "@/components/VerifyEmailCodeForm";

interface FormData {
  username: string;
  password: string;
}

export default function Login() {
  const { t } = useTranslation();

  const { data: config } = useConfig();
  const signIn = useSignIn();

  const [submitLoader, setSubmitLoader] = useState(false);

  const [form, setForm] = useState<FormData>({
    username: "",
    password: "",
  });

  const [verifyEmail, setVerifyEmail] = useState(false);

  async function loginUser(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();

    if (form.username !== "" && form.password !== "") {
      setSubmitLoader(true);

      const load = toast.loading(t("authenticating"));

      const res = await signIn({
        username: form.username,
        password: form.password,
      });

      toast.dismiss(load);

      setSubmitLoader(false);

      // A verification code was emailed, ask for it while we still have the password
      if (res.error === "Email not verified.") setVerifyEmail(true);
      else if (!res.ok) toast.error(res.error || t("invalid_credentials"));
    } else {
      toast.error(t("fill_all_fields"));
    }
  }

  async function verifyEmailCode(code: string) {
    const res = await signIn({
      username: form.username,
      password: form.password,
      code,
    });

    if (!res.ok) toast.error(res.error || t("invalid_credentials"));
  }

  function displayLoginCredential() {
    return (
      <>
        {config?.DEMO && config?.DEMO_USERNAME && config?.DEMO_PASSWORD && (
          <div className="p-3 shadow-lg border border-primary rounded-xl">
            <div className="flex flex-col gap-2 items-center text-center w-full">
              <div className="flex items-center gap-2">
                <svg
                  xmlns="http://www.w3.org/2000/svg"
                  fill="none"
                  viewBox="0 0 24 24"
                  className="stroke-info h-6 w-6 shrink-0"
                >
                  <path
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    strokeWidth="2"
                    d="M13 16h-1v-4h-1m1-4h.01M21 12a9 9 0 11-18 0 9 9 0 0118 0z"
                  ></path>
                </svg>
                <p className="font-bold">{t("demo_title")}</p>
              </div>
              <div className="text-xs">{t("demo_desc")}</div>
              <Button
                type="button"
                variant="primary"
                size="full"
                disabled={submitLoader}
                onClick={async () => {
                  setSubmitLoader(true);

                  const load = toast.loading(t("authenticating"));

                  setForm({
                    username: config?.DEMO_USERNAME as string,
                    password: config?.DEMO_PASSWORD as string,
                  });
                  const res = await signIn({
                    username: config?.DEMO_USERNAME as string,
                    password: config?.DEMO_PASSWORD as string,
                  });

                  toast.dismiss(load);

                  setSubmitLoader(false);

                  if (!res.ok)
                    toast.error(res.error || t("invalid_credentials"));
                }}
              >
                {t("demo_button")}
              </Button>
            </div>
          </div>
        )}

        <div>
          <TextInput
            name="username"
            autoFocus={true}
            placeholder={
              config?.EMAIL_PROVIDER ? t("username_or_email") : t("username")
            }
            value={form.username}
            className="bg-base-100"
            data-testid="username-input"
            onChange={(e) => setForm({ ...form, username: e.target.value })}
          />
        </div>
        <div className="w-full">
          <TextInput
            type="password"
            placeholder={t("password")}
            value={form.password}
            className="bg-base-100"
            data-testid="password-input"
            onChange={(e) => setForm({ ...form, password: e.target.value })}
          />
          {config?.EMAIL_PROVIDER && (
            <div className="w-fit ml-auto mt-1">
              <Link
                to={"/forgot"}
                className="text-neutral font-semibold"
                data-testid="forgot-password-link"
              >
                {t("forgot_password")}
              </Link>
            </div>
          )}
        </div>
        <Button
          type="submit"
          size="full"
          variant="accent"
          data-testid="submit-login-button"
          disabled={submitLoader}
        >
          {t("login")}
        </Button>
      </>
    );
  }

  function displayRegistration() {
    if (config && !config.DISABLE_REGISTRATION) {
      return (
        <div className="flex items-baseline gap-1 justify-center">
          <p className="w-fit text-gray-500 dark:text-gray-400">
            {t("new_here")}
          </p>
          <Link
            to={"/register"}
            className="font-semibold"
            data-testid="register-link"
          >
            {t("sign_up")}
          </Link>
        </div>
      );
    }
  }

  if (verifyEmail)
    return (
      <VerifyEmailCodeForm email={form.username} onVerify={verifyEmailCode} />
    );

  return (
    <CenteredForm header={t("sign_in_to_linkwarden")}>
      <form onSubmit={loginUser}>
        <div
          className="mx-auto flex flex-col gap-3 justify-between max-w-md min-w-80 w-full"
          data-testid="login-form"
        >
          {displayLoginCredential()}
          {displayRegistration()}
        </div>
      </form>
    </CenteredForm>
  );
}
