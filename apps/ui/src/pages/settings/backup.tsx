import { ReactNode, useEffect, useState } from "react";
import { Navigate, useSearchParams } from "react-router";
import { useTranslation } from "react-i18next";
import toast from "react-hot-toast";
import { useConfig } from "@linkwarden/router/config";
import {
  BACKUP_CONNECT_URL,
  useBackupStatus,
  useRunBackup,
} from "@linkwarden/router/backup";
import { Button } from "@/components/ui/button";
import { Separator } from "@/components/ui/separator";
import DisconnectBackupModal from "@/components/ModalContent/DisconnectBackupModal";

const BYTE_UNITS = ["B", "KB", "MB", "GB", "TB"];

const formatBytes = (bytes: number, locale?: string) => {
  let value = bytes;
  let unit = 0;
  while (value >= 1024 && unit < BYTE_UNITS.length - 1) {
    value /= 1024;
    unit++;
  }
  return `${value.toLocaleString(locale, {
    maximumFractionDigits: unit === 0 ? 0 : 1,
  })} ${BYTE_UNITS[unit]}`;
};

function Field({
  label,
  testId,
  children,
}: {
  label: string;
  testId: string;
  children: ReactNode;
}) {
  return (
    <div className="flex flex-col gap-1">
      <p className="text-sm text-neutral">{label}</p>
      <div data-testid={testId}>{children}</div>
    </div>
  );
}

export default function Page() {
  const { t } = useTranslation();
  const { data: config } = useConfig();
  const enabled = config?.GOOGLE_DRIVE_BACKUP === true;
  const { data: backup, error: loadError } = useBackupStatus({ enabled });
  const runBackup = useRunBackup();
  const [disconnectModal, setDisconnectModal] = useState(false);
  const [searchParams, setSearchParams] = useSearchParams();

  // The OAuth callback lands here with ?connected=1 or ?error=<code>: say so
  // once, then drop the parameters so a reload doesn't repeat it.
  useEffect(() => {
    const connected = searchParams.get("connected");
    const error = searchParams.get("error");
    if (connected === null && error === null) return;

    if (connected === "1")
      toast.success(t("backup_connected"), { id: "backup-connected" });
    if (error !== null)
      toast.error(
        t(`backup_error_${error}`, {
          defaultValue: t("backup_error_unknown", { code: error }),
        }),
        { id: "backup-error" }
      );

    const rest = new URLSearchParams(searchParams);
    rest.delete("connected");
    rest.delete("error");
    setSearchParams(rest, { replace: true });
  }, [searchParams]);

  if (config && !enabled) return <Navigate to="/settings/account" replace />;

  const formatDate = (date: string) =>
    new Date(date).toLocaleString(t("locale"), {
      dateStyle: "medium",
      timeStyle: "short",
    });

  const runNow = () => {
    runBackup.mutate(undefined, {
      onSettled: (_, error) => {
        if (error) toast.error(error.message);
        else toast.success(t("backup_started"));
      },
    });
  };

  const lastRun = backup?.lastRun;

  // Also shown when not connected: a revoked token disconnects the account
  // and leaves the failed run's error as the reason.
  const lastRunError = lastRun?.status === "failed" && lastRun.error && (
    <div
      className="flex items-start gap-2 rounded-lg border border-error/50 bg-error/10 text-error p-3 break-words"
      data-testid="backup-last-run-error"
    >
      <i className="bi-exclamation-octagon"></i>
      <p className="min-w-0">{lastRun.error}</p>
    </div>
  );

  return (
    <>
      <div className="flex items-center gap-2">
        <i className="bi-cloud-arrow-up text-primary text-2xl"></i>
        <p className="capitalize text-3xl font-semibold tracking-tight inline">
          {t("backup")}
        </p>
      </div>

      <Separator className="my-3" />

      <div className="flex flex-col gap-5" data-testid="backup-page">
        <p>{t("backup_description")}</p>

        {loadError && (
          <p className="text-error" data-testid="backup-load-error">
            {loadError.message}
          </p>
        )}

        {backup && !backup.connected && (
          <div className="flex flex-col gap-3">
            <p data-testid="backup-not-connected">
              {t("backup_not_connected")}
            </p>
            {lastRunError}
            <Button asChild variant="primary" className="w-fit">
              <a href={BACKUP_CONNECT_URL} data-testid="backup-connect">
                <i className="bi-google text-lg"></i>
                {t("backup_connect")}
              </a>
            </Button>
          </div>
        )}

        {backup?.connected && (
          <>
            <div className="flex flex-col sm:flex-row sm:items-center gap-3 bg-base-200 border border-neutral-content rounded-lg p-3">
              <div className="flex items-center gap-2 grow min-w-0">
                <i className="bi-check-circle-fill text-success text-xl"></i>
                <p className="truncate">
                  {t("backup_connected_as")}{" "}
                  <span className="font-semibold" data-testid="backup-email">
                    {backup.email || t("backup_unknown_account")}
                  </span>
                </p>
              </div>
              <Button
                variant="outline"
                className="w-fit hover:text-error"
                onClick={() => setDisconnectModal(true)}
                data-testid="backup-disconnect"
              >
                <i className="bi-x-circle"></i>
                {t("backup_disconnect")}
              </Button>
            </div>

            <div className="grid sm:grid-cols-2 gap-4">
              <Field label={t("backup_last_run")} testId="backup-last-run-time">
                {lastRun
                  ? formatDate(lastRun.finishedAt || lastRun.startedAt)
                  : t("backup_never")}
              </Field>

              <Field label={t("backup_status")} testId="backup-status">
                {backup.running ? (
                  <span
                    className="flex items-center gap-2 text-primary"
                    data-testid="backup-running"
                  >
                    <i className="bi-arrow-repeat animate-spin"></i>
                    {t("backup_running")}
                  </span>
                ) : lastRun?.status === "success" ? (
                  <span
                    className="flex items-center gap-2 text-success"
                    data-status="success"
                  >
                    <i className="bi-check-circle"></i>
                    {t("backup_status_success")}
                  </span>
                ) : lastRun?.status === "failed" ? (
                  <span
                    className="flex items-center gap-2 text-error"
                    data-status="failed"
                  >
                    <i className="bi-exclamation-triangle"></i>
                    {t("backup_status_failed")}
                  </span>
                ) : (
                  "-"
                )}
              </Field>

              {lastRun && (
                <Field
                  label={t("backup_uploaded")}
                  testId="backup-last-run-files"
                >
                  {t("backup_files_bytes", {
                    count: lastRun.filesUploaded,
                    bytes: formatBytes(lastRun.bytesUploaded, t("locale")),
                  })}
                  {lastRun.filesDeleted > 0 && (
                    <span className="text-neutral">
                      {" · "}
                      {t("backup_files_deleted", {
                        count: lastRun.filesDeleted,
                      })}
                    </span>
                  )}
                </Field>
              )}

              <Field label={t("backup_next_run")} testId="backup-next-run">
                {backup.nextRunAt ? formatDate(backup.nextRunAt) : "-"}
              </Field>
            </div>

            {lastRunError}

            <Button
              variant="primary"
              className="w-fit"
              onClick={runNow}
              disabled={backup.running || runBackup.isPending}
              data-testid="backup-run-now"
            >
              <i className="bi-cloud-arrow-up text-lg"></i>
              {t("backup_now")}
            </Button>
          </>
        )}
      </div>

      {disconnectModal && backup && (
        <DisconnectBackupModal
          email={backup.email}
          onClose={() => setDisconnectModal(false)}
        />
      )}
    </>
  );
}
