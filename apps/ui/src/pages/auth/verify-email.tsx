import { signOut } from "@linkwarden/router/session";
import { useNavigate, useSearchParams } from "react-router";
import { useEffect } from "react";
import toast from "react-hot-toast";
import { useTranslation } from "react-i18next";

const VerifyEmail = () => {
  const navigate = useNavigate();
  const [searchParams] = useSearchParams();
  const { t } = useTranslation();

  useEffect(() => {
    const token = searchParams.get("token");

    if (!token) {
      navigate("/login");
    }

    // Verify token

    fetch(`/api/v1/auth/verify-email?token=${token}`, {
      method: "POST",
    }).then((res) => {
      if (res.ok) {
        toast.success(t("email_verified_signing_out"));
        setTimeout(() => {
          signOut();
        }, 3000);
      } else {
        toast.error(t("invalid_token"));
      }
    });

    console.log(token);
  }, []);

  return <></>;
};

export default VerifyEmail;
