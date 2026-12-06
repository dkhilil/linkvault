import { useState } from "react";
import { toast } from "react-hot-toast";
import { signOut, useSession } from "@linkwarden/router/session";
import { useTranslation } from "react-i18next";
import Modal from "../Modal";
import TextInput from "@/components/TextInput";
import { Button } from "@/components/ui/button";
import { Separator } from "../ui/separator";

type Props = {
  onClose: Function;
};

export default function DeleteOwnAccountModal({ onClose }: Props) {
  const { t } = useTranslation();
  const { data } = useSession();

  const [password, setPassword] = useState("");
  const [submitLoader, setSubmitLoader] = useState(false);

  const canDelete = password !== "";

  const submit = async () => {
    if (!canDelete || submitLoader) return;

    setSubmitLoader(true);
    const load = toast.loading(t("deleting_message"));

    const response = await fetch(`/api/v1/users/${data?.user.id}`, {
      method: "DELETE",
      headers: {
        "Content-Type": "application/json",
      },
      body: JSON.stringify({ password }),
    });

    const message = (await response.json()).response;

    toast.dismiss(load);

    if (response.ok) {
      signOut();
    } else {
      toast.error(message);
      setSubmitLoader(false);
    }
  };

  return (
    <Modal toggleModal={onClose}>
      <p className="text-xl font-semibold tracking-tight text-red-500">
        {t("delete_account")}
      </p>

      <Separator className="my-3" />

      <div className="flex flex-col gap-3">
        <p>{t("delete_warning")}</p>

        <div>
          <p className="mb-2 font-semibold">{t("confirm_password")}</p>
          <TextInput
            value={password}
            onChange={(e) => setPassword(e.target.value)}
            placeholder="••••••••••••••"
            className="bg-base-100"
            type="password"
          />
        </div>

        <Button
          className="ml-auto"
          variant="destructive"
          disabled={!canDelete || submitLoader}
          onClick={submit}
        >
          <i className="bi-trash text-xl" />
          {t("delete_your_account")}
        </Button>
      </div>
    </Modal>
  );
}
