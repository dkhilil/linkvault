import { useQuery } from "@tanstack/react-query";

export type Config = {
  DISABLE_REGISTRATION: boolean | null;
  ADMIN: number | null;
  RSS_POLLING_INTERVAL_MINUTES: number | null;
  EMAIL_PROVIDER: boolean | null;
  MAX_FILE_BUFFER: number | null;
  USER_CONTENT_DOMAIN: string | null;
  INSTANCE_VERSION: string | null;
  DEMO: boolean | null;
  DEMO_USERNAME: string | null;
  DEMO_PASSWORD: string | null;
  POSTHOG_KEY: string | null;
  POSTHOG_HOST: string | null;
  GOOGLE_DRIVE_BACKUP: boolean;
  CHAT: boolean;
};

const normalizeVersion = (version?: string | null) => {
  if (!version) return null;

  return version
    .replace(/^v/i, "")
    .split("-")[0]
    .split(".")
    .map((part) => Number(part.replace(/\D/g, "")) || 0);
};

const compareInstanceVersions = (a?: string | null, b?: string | null) => {
  const normalizedA = normalizeVersion(a);
  const normalizedB = normalizeVersion(b);

  if (!normalizedA || !normalizedB) return -1;

  const length = Math.max(normalizedA.length, normalizedB.length);

  for (let index = 0; index < length; index++) {
    const left = normalizedA[index] ?? 0;
    const right = normalizedB[index] ?? 0;

    if (left > right) return 1;
    if (left < right) return -1;
  }

  return 0;
};

const isAtLeastInstanceVersion = (
  version?: string | null,
  minimumVersion?: string | null
) => {
  return compareInstanceVersions(version, minimumVersion) >= 0;
};

const useConfig = () => {
  return useQuery({
    queryKey: ["config"],
    queryFn: async () => {
      const response = await fetch("/api/v1/config");
      const data = await response.json();

      return data.response as Config;
    },
  });
};

export { useConfig, compareInstanceVersions, isAtLeastInstanceVersion };
