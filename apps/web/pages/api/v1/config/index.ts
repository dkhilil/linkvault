import type { NextApiRequest, NextApiResponse } from "next";
import * as process from "process";

export default function handler(req: NextApiRequest, res: NextApiResponse) {
  return res.status(200).json({ response: getEnvData() });
}

export const getEnvData = () => {
  return {
    DISABLE_REGISTRATION:
      process.env.NEXT_PUBLIC_DISABLE_REGISTRATION === "true" || null,
    ADMIN: Number(process.env.NEXT_PUBLIC_ADMIN) || null,
    RSS_POLLING_INTERVAL_MINUTES:
      Number(process.env.NEXT_PUBLIC_RSS_POLLING_INTERVAL_MINUTES) || null,
    EMAIL_PROVIDER: process.env.NEXT_PUBLIC_EMAIL_PROVIDER === "true" || null,
    MAX_FILE_BUFFER: Number(process.env.NEXT_PUBLIC_MAX_FILE_BUFFER) || null,
    USER_CONTENT_DOMAIN: process.env.NEXT_PUBLIC_USER_CONTENT_DOMAIN || null,
    INSTANCE_VERSION: process.env.version,
    DEMO: process.env.NEXT_PUBLIC_DEMO === "true" || null,
    DEMO_USERNAME:
      (process.env.NEXT_PUBLIC_DEMO === "true" &&
        process.env.NEXT_PUBLIC_DEMO_USERNAME) ||
      null,
    DEMO_PASSWORD:
      (process.env.NEXT_PUBLIC_DEMO === "true" &&
        process.env.NEXT_PUBLIC_DEMO_PASSWORD) ||
      null,
    ...getPostHogConfig(),
  };
};

// Usage analytics are only set up on Linkwarden Cloud. The browser gets the
// key from this route, so the variables aren't NEXT_PUBLIC_*, which Next
// would bake into the build, and are read when the server runs instead.
const getPostHogConfig = () => {
  const key = process.env.POSTHOG_KEY;
  const host = process.env.POSTHOG_HOST;

  if (!key || !host) return { POSTHOG_KEY: null, POSTHOG_HOST: null };

  return { POSTHOG_KEY: key, POSTHOG_HOST: host };
};
