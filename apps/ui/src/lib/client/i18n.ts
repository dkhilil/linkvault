import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import { DEFAULT_LANGUAGE, LANGUAGES } from "@linkwarden/lib/languages";

// Each language is its own chunk, fetched the first time it is needed.
const translations = import.meta.glob<Record<string, string>>(
  "../../locales/*/common.json",
  { import: "default" }
);

// Exact match first (zh-TW), then the base language (pt -> pt-BR).
export function matchLanguage(preferred: readonly string[]): string {
  for (const language of preferred) {
    if (LANGUAGES.includes(language)) return language;
    const base = language.split("-")[0];
    const partial = LANGUAGES.find((l) => l.split("-")[0] === base);
    if (partial) return partial;
  }
  return DEFAULT_LANGUAGE;
}

export async function initI18n() {
  await i18n
    .use({
      type: "backend",
      read(
        language: string,
        _namespace: string,
        callback: (error: unknown, data: Record<string, string> | null) => void
      ) {
        const load = translations[`../../locales/${language}/common.json`];
        if (!load) return callback(new Error(`No locale ${language}`), null);
        load().then(
          (data) => callback(null, data),
          (error) => callback(error, null)
        );
      },
    })
    .use(initReactI18next)
    .init({
      lng: matchLanguage(navigator.languages),
      fallbackLng: DEFAULT_LANGUAGE,
      supportedLngs: LANGUAGES,
      ns: ["common"],
      defaultNS: "common",
      interpolation: { escapeValue: false },
      react: { useSuspense: false },
    });
}

export default i18n;
