import { useTranslation } from "react-i18next";
import SecondarySidebar from "@/components/SecondarySidebar";
import { useConfig } from "@linkwarden/router/config";

export default function AdminSidebar({
  className,
  toggleSidebar,
  sidebarIsCollapsed,
}: {
  className?: string;
  toggleSidebar?: () => void;
  sidebarIsCollapsed?: boolean;
}) {
  const { t } = useTranslation();
  const { data: config } = useConfig();

  return (
    <SecondarySidebar
      className={className}
      toggleSidebar={toggleSidebar}
      sidebarIsCollapsed={sidebarIsCollapsed}
      links={[
        {
          title: t("user_administration"),
          href: "/admin/user-administration",
          icon: "bi-people",
        },
        {
          title: t("background_jobs"),
          href: "/admin/background-jobs",
          icon: "bi-gear-wide-connected",
        },
        ...(config?.CHAT
          ? [
              {
                title: t("chat_models"),
                href: "/admin/chat-models",
                icon: "bi-cpu",
              },
            ]
          : []),
      ]}
    />
  );
}
