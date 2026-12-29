import { useEffect } from "react";
import { useTranslation } from "react-i18next";
import { useNavigate } from "react-router";
import { useChatModels } from "@linkwarden/router/chat";
import { useConfig } from "@linkwarden/router/config";
import { useUser } from "@linkwarden/router/user";
import { Separator } from "@/components/ui/separator";
import ModelSelection from "@/components/InputSelect/ModelSelection";

export default function Page() {
  const { t } = useTranslation();
  const { data: config } = useConfig();
  const { data: user } = useUser();
  const navigate = useNavigate();

  const isAdmin = !!config && !!user?.id && user.id === (config.ADMIN || 1);
  const chatOn = config?.CHAT === true;

  useEffect(() => {
    // user starts as an empty placeholder; only redirect once it has loaded
    if (config && user?.id && user.id !== (config.ADMIN || 1)) {
      navigate("/dashboard", { replace: true });
    }
  }, [config, user]);

  const models = useChatModels({ enabled: isAdmin && chatOn });

  return (
    <>
      <div className="flex items-center gap-2">
        <i className="bi-cpu text-primary text-2xl"></i>
        <p className="capitalize text-3xl font-semibold tracking-tight inline">
          {t("chat_models")}
        </p>
      </div>

      <Separator className="my-3" />

      <p className="mb-1">{t("chat_models_desc")}</p>
      <p className="text-neutral text-sm mb-6">{t("embedding_model_fixed")}</p>

      {config && !chatOn ? (
        <p>{t("chat_not_configured")}</p>
      ) : models.error ? (
        <p role="alert" className="text-error">
          {models.error.message}
        </p>
      ) : models.data ? (
        <>
          <ModelSelection
            kind="chat"
            title={t("answering_model")}
            description={t("answering_model_desc")}
            picker={models.data.chat}
          />
          <ModelSelection
            kind="rerank"
            title={t("reranking_model")}
            description={t("reranking_model_desc")}
            picker={models.data.rerank}
          />
        </>
      ) : (
        <p className="text-neutral">{t("chat_models_loading")}</p>
      )}
    </>
  );
}
