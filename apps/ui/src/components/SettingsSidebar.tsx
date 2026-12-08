import { useTranslation } from "react-i18next";
import SecondarySidebar, {
  SecondarySidebarLink,
} from "@/components/SecondarySidebar";
import { useConfig } from "@linkwarden/router/config";

export default function SettingsSidebar({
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

  const links: SecondarySidebarLink[] = [
    {
      title: t("account"),
      href: "/settings/account",
      icon: "bi-person",
    },
    {
      title: t("preference"),
      href: "/settings/preference",
      icon: "bi-sliders",
    },
    {
      title: "RSS Subscriptions",
      href: "/settings/rss-subscriptions",
      icon: "bi-rss",
    },
    {
      title: t("access_tokens"),
      href: "/settings/access-tokens",
      icon: "bi-key",
    },
    {
      title: t("password"),
      href: "/settings/password",
      icon: "bi-lock",
    },
    ...(config?.GOOGLE_DRIVE_BACKUP
      ? [
          {
            title: t("backup"),
            href: "/settings/backup",
            icon: "bi-cloud-arrow-up",
          },
        ]
      : []),
  ];

  return (
    <SecondarySidebar
      className={className}
      toggleSidebar={toggleSidebar}
      sidebarIsCollapsed={sidebarIsCollapsed}
      links={links}
    />
  );
}
