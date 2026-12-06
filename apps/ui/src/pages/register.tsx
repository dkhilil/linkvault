import { Link, useNavigate } from "react-router";
import { useState, FormEvent } from "react";
import { toast } from "react-hot-toast";
import { useSignIn } from "@linkwarden/router/session";
import CenteredForm from "@/components/CenteredForm";
import TextInput from "@/components/TextInput";
import { Button } from "@/components/ui/button";
import { useTranslation } from "react-i18next";
import { useConfig } from "@linkwarden/router/config";
import VerifyEmailCodeForm from "@/components/VerifyEmailCodeForm";

type FormData = {
  name: string;
  username?: string;
  email?: string;
  password: string;
};

export default function Register() {
  const { t } = useTranslation();
  const [submitLoader, setSubmitLoader] = useState(false);
  const navigate = useNavigate();
  const signIn = useSignIn();

  const { data: config } = useConfig();

  const [form, setForm] = useState<FormData>({
    name: "",
    username: config?.EMAIL_PROVIDER ? undefined : "",
    email: config?.EMAIL_PROVIDER ? "" : undefined,
    password: "",
  });

  const [verifyEmail, setVerifyEmail] = useState(false);

  async function registerUser(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();

    if (!submitLoader) {
      const checkFields = () => {
        if (config?.EMAIL_PROVIDER) {
          return form.name !== "" && form.email !== "" && form.password !== "";
        } else {
          return (
            form.name !== "" && form.username !== "" && form.password !== ""
          );
        }
      };

      if (checkFields()) {
        if (form.password.length < 8)
          return toast.error(t("password_too_short"));
        const { ...request } = form;

        setSubmitLoader(true);

        const load = toast.loading(t("creating_account"));

        const response = await fetch("/api/v1/users", {
          body: JSON.stringify(request),
          headers: {
            "Content-Type": "application/json",
          },
          method: "POST",
        });

        const data = await response.json();

        toast.dismiss(load);
        setSubmitLoader(false);

        if (response.ok) {
          if (form.email && config?.EMAIL_PROVIDER) {
            // Logging in emails a verification code, which is then entered
            // together with this password
            await signIn({
              username: form.email,
              password: form.password,
            });

            setVerifyEmail(true);
          } else if (!config?.EMAIL_PROVIDER) navigate("/login");

          toast.success(t("account_created"));
        } else {
          toast.error(data.response);
        }
      } else {
        toast.error(t("fill_all_fields"));
      }
    }
  }

  async function verifyEmailCode(code: string) {
    const res = await signIn({
      username: form.email as string,
      password: form.password,
      code,
    });

    if (!res.ok) toast.error(res.error || t("invalid_credentials"));
  }

  if (verifyEmail && form.email)
    return (
      <VerifyEmailCodeForm email={form.email} onVerify={verifyEmailCode} />
    );

  return (
    <CenteredForm
      header={t("reimagine_how_you_save_links")}
      text={t("register_desc")}
      data-testid="registration-form"
    >
      {config?.DISABLE_REGISTRATION ? (
        <div className="flex flex-col gap-3 justify-between max-w-[30rem] min-w-80 w-full">
          <p>{t("registration_disabled")}</p>
        </div>
      ) : (
        <form onSubmit={registerUser}>
          <div className="flex flex-col gap-3 justify-between max-w-[30rem] min-w-80 w-full mx-auto">
            <div>
              <TextInput
                autoFocus={true}
                placeholder={t("display_name")}
                value={form.name}
                className="bg-base-100"
                data-testid="display-name-input"
                onChange={(e) => setForm({ ...form, name: e.target.value })}
              />
            </div>

            {config?.EMAIL_PROVIDER ? undefined : (
              <div>
                <TextInput
                  placeholder={t("username")}
                  value={form.username}
                  className="bg-base-100"
                  data-testid="username-input"
                  onChange={(e) =>
                    setForm({ ...form, username: e.target.value })
                  }
                />
              </div>
            )}

            {config?.EMAIL_PROVIDER && (
              <div>
                <TextInput
                  type="email"
                  placeholder={t("email")}
                  value={form.email}
                  className="bg-base-100"
                  data-testid="email-input"
                  onChange={(e) => setForm({ ...form, email: e.target.value })}
                />
              </div>
            )}

            <div className="w-full">
              <TextInput
                type="password"
                placeholder={t("password")}
                value={form.password}
                className="bg-base-100"
                data-testid="password-input"
                onChange={(e) => setForm({ ...form, password: e.target.value })}
              />
            </div>

            <Button
              type="submit"
              variant="primary"
              disabled={submitLoader}
              size="full"
              data-testid="register-button"
            >
              {t("sign_up")}
            </Button>

            <div>
              <div className="text-neutral text-center flex items-baseline gap-1 justify-center">
                <p className="w-fit text-neutral">{t("already_registered")}</p>
                <Link
                  to={"/login"}
                  className="font-bold text-base-content"
                  data-testid="login-link"
                >
                  {t("login")}
                </Link>
              </div>
            </div>
          </div>
        </form>
      )}
    </CenteredForm>
  );
}
