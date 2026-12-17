import { useState } from "react";
import { Link } from "react-router";
import { useTranslation } from "react-i18next";
import toast from "react-hot-toast";
import { useConfig } from "@linkwarden/router/config";
import { useFiledLinks, useUndoFiling } from "@linkwarden/router/suggestions";
import { Button } from "./ui/button";

// On the Unorganized collection: the links saved there that were filed
// into a collection by themselves lately, each with a way back.
export default function FiledLinks() {
  const { t } = useTranslation();
  const { data: config } = useConfig();
  const { data: filed } = useFiledLinks({ enabled: config?.CHAT === true });
  const undo = useUndoFiling();
  const [open, setOpen] = useState(false);

  if (!filed || filed.length === 0) return null;

  return (
    <details
      className="rounded-md border border-neutral-content p-3 text-sm"
      open={open}
      onToggle={(e) => setOpen((e.target as HTMLDetailsElement).open)}
      data-testid="filed-links"
    >
      <summary className="cursor-pointer select-none">
        {t("filed_automatically", { count: filed.length })}
      </summary>
      <p className="text-neutral text-xs mt-1">
        {t("filed_automatically_desc")}
      </p>
      <ul className="mt-2 flex flex-col gap-2">
        {filed.map((link) => (
          <li
            key={link.id}
            className="flex flex-wrap items-center justify-between gap-2"
          >
            <div className="min-w-0">
              <Link
                to={`/links/${link.id}`}
                className="block truncate hover:underline"
              >
                {link.name || link.url}
              </Link>
              <p className="text-neutral text-xs truncate">
                <i className="bi-arrow-return-right mr-1" />
                {link.collection.path}
              </p>
            </div>
            <Button
              size="sm"
              variant="outline"
              disabled={undo.isPending}
              onClick={async () => {
                try {
                  await undo.mutateAsync(link.id);
                  toast.success(
                    t("suggestion_undone", { collection: "Unorganized" })
                  );
                } catch (error) {
                  toast.error((error as Error).message);
                }
              }}
            >
              {t("suggestion_undo")}
            </Button>
          </li>
        ))}
      </ul>
    </details>
  );
}
