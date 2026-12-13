import { useEffect, useState } from "react";
import { useUser } from "@linkwarden/router/user";

// index.html reads this key before the first paint, so a page load (and the
// sign-in page, which has no user) starts in the theme last shown instead of
// flashing the default dark one.
const THEME_STORAGE_KEY = "theme";

const THEME_COLORS = { dark: "#07080a", light: "#f5f6f8" } as const;

export default function useTheme() {
  const { data: user } = useUser();

  const [systemTheme, setSystemTheme] = useState<"dark" | "light">(() =>
    typeof window !== "undefined" &&
    window.matchMedia("(prefers-color-scheme: dark)").matches
      ? "dark"
      : "light"
  );

  useEffect(() => {
    const media = window.matchMedia("(prefers-color-scheme: dark)");
    const handleChange = () => setSystemTheme(media.matches ? "dark" : "light");

    handleChange();
    media.addEventListener("change", handleChange);
    return () => media.removeEventListener("change", handleChange);
  }, []);

  const theme = (user?.theme === "auto" ? systemTheme : user?.theme) as
    | "dark"
    | "light"
    | undefined;

  useEffect(() => {
    if (!theme) return;
    document.documentElement.setAttribute("data-theme", theme);
    document
      .querySelector('meta[name="theme-color"]')
      ?.setAttribute("content", THEME_COLORS[theme]);
    localStorage.setItem(THEME_STORAGE_KEY, theme);
  }, [theme]);

  return theme;
}
