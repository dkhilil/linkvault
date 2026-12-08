import Modal from "../Modal";
import { Button } from "@/components/ui/button";
import { useTranslation } from "react-i18next";
import toast from "react-hot-toast";
import { useDisconnectBackup } from "@linkwarden/router/backup";
import { Separator } from "../ui/separator";

type Props = {
  onClose: Function;
  email: string | null;
};

export default function DisconnectBackupModal({ onClose, email }: Props) {
  const { t } = useTranslation();
  const disconnectBackup = useDisconnectBackup();

  const submit = () => {
    const load = toast.loading(t("backup_disconnecting"));

    disconnectBackup.mutate(undefined, {
      onSettled: (_, error) => {
        toast.dismiss(load);

        if (error) {
          toast.error(error.message);
        } else {
          onClose();
          toast.success(t("backup_disconnected"));
        }
      },
    });
  };

  return (
    <Modal toggleModal={onClose}>
      <p className="text-xl font-semibold tracking-tight text-red-500">
        {t("backup_disconnect_title")}
      </p>

      <Separator className="my-3" />

      <div className="flex flex-col gap-3">
        <p>
          {email
            ? t("backup_disconnect_confirmation_email", { email })
            : t("backup_disconnect_confirmation")}
        </p>

        <Button
          className="ml-auto"
          variant="destructive"
          onClick={submit}
          disabled={disconnectBackup.isPending}
          data-testid="backup-disconnect-confirm"
        >
          <i className="bi-x-circle text-xl" />
          {t("backup_disconnect")}
        </Button>
      </div>
    </Modal>
  );
}
