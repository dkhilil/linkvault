import React, { useState } from "react";
import NewTokenModal from "@/components/ModalContent/NewTokenModal";
import RevokeTokenModal from "@/components/ModalContent/RevokeTokenModal";
import type { AccessToken } from "@linkwarden/prisma/client";
import { useTranslation } from "react-i18next";
import { useTokens } from "@linkwarden/router/tokens";
import { Button } from "@/components/ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { Separator } from "@/components/ui/separator";

export default function Page() {
  const [newTokenModal, setNewTokenModal] = useState(false);
  const [revokeTokenModal, setRevokeTokenModal] = useState(false);
  const [selectedToken, setSelectedToken] = useState<AccessToken | null>(null);
  const { t } = useTranslation();

  const openRevokeModal = (token: AccessToken) => {
    setSelectedToken(token);
    setRevokeTokenModal(true);
  };

  const { data: tokens = [] } = useTokens();

  return (
    <>
      <div className="flex items-center gap-2">
        <i className="bi-key text-primary text-2xl"></i>
        <p className="capitalize text-3xl font-semibold tracking-tight inline">
          {t("access_tokens")}
        </p>
      </div>

      <Separator className="my-3" />

      <div className="flex flex-col gap-3">
        <p>{t("access_tokens_description")}</p>

        <Button
          className="ml-auto"
          variant="primary"
          onClick={() => {
            setNewTokenModal(true);
          }}
        >
          {t("new_token")}
        </Button>

        {tokens.length > 0 && (
          <table className="table mt-2 overflow-x-auto">
            <thead>
              <tr>
                <th>{t("name")}</th>
                <th>{t("created")}</th>
                <th>{t("expires")}</th>
                <th></th>
              </tr>
            </thead>
            <tbody>
              {tokens.map((token, i) => (
                <React.Fragment key={i}>
                  <tr>
                    <td className={token.isSession ? "text-primary" : ""}>
                      {token.isSession ? (
                        <TooltipProvider>
                          <Tooltip>
                            <TooltipTrigger> {token.name}</TooltipTrigger>
                            <TooltipContent>
                              <p>{t("permanent_session")}</p>
                            </TooltipContent>
                          </Tooltip>
                        </TooltipProvider>
                      ) : (
                        token.name
                      )}
                    </td>
                    <td>
                      {new Date(token.createdAt).toLocaleDateString(
                        t("locale"),
                        {
                          month: "short",
                          day: "numeric",
                          year: "numeric",
                        }
                      )}
                    </td>
                    <td>
                      {new Date(token.expires).toLocaleDateString(t("locale"), {
                        month: "short",
                        day: "numeric",
                        year: "numeric",
                      })}
                    </td>
                    <td>
                      <Button
                        variant="ghost"
                        size="icon"
                        className="hover:text-error ml-auto block"
                        onClick={() => openRevokeModal(token as AccessToken)}
                      >
                        <i className="bi-x text-lg"></i>
                      </Button>
                    </td>
                  </tr>
                </React.Fragment>
              ))}
            </tbody>
          </table>
        )}
      </div>

      {newTokenModal && (
        <NewTokenModal onClose={() => setNewTokenModal(false)} />
      )}
      {revokeTokenModal && selectedToken && (
        <RevokeTokenModal
          onClose={() => {
            setRevokeTokenModal(false);
            setSelectedToken(null);
          }}
          activeToken={selectedToken}
        />
      )}
    </>
  );
}
