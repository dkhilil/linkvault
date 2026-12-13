import { useTranslation } from "react-i18next";
import { Button } from "./ui/button";
import {
  Tooltip,
  TooltipContent,
  TooltipProvider,
  TooltipTrigger,
} from "@/components/ui/tooltip";
import { useUpdateUserPreference } from "@linkwarden/router/user";
import useTheme from "@/hooks/useTheme";
import { cn } from "@/lib/utils";

type Props = {
  hideInMobile?: boolean;
  align?: "left" | "right" | "top" | "bottom";
};

// Switches between light and dark in one click, starting from the theme on
// screen; "System" stays available in the profile menu and in Preferences.
export default function ToggleDarkMode({ hideInMobile, align }: Props) {
  const { t } = useTranslation();
  const theme = useTheme();
  const updateUserPreference = useUpdateUserPreference();

  if (!theme) return null;

  const next = theme === "dark" ? "light" : "dark";

  return (
    <TooltipProvider>
      <Tooltip>
        <TooltipTrigger asChild>
          <Button
            variant="ghost"
            size="icon"
            className={cn("shrink-0", hideInMobile && "hidden sm:inline-flex")}
            onClick={() => updateUserPreference.mutate({ theme: next })}
            aria-label={t("switch_to", { theme: t(next) })}
          >
            <i className={next === "light" ? "bi-sun" : "bi-moon"} />
          </Button>
        </TooltipTrigger>
        <TooltipContent side={align || "bottom"}>
          {t("switch_to", { theme: t(next) })}
        </TooltipContent>
      </Tooltip>
    </TooltipProvider>
  );
}
