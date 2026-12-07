import { afterAll, beforeAll, describe, expect, it, vi } from "vitest";
import { Readable } from "stream";
import crypto from "crypto";
import { encode, JWT } from "next-auth/jwt";

// A self-hosted instance has no PostHog key or host. Every route that records
// usage analytics on Linkwarden Cloud runs here against a real database
// (DATABASE_URL) with the real posthog-node, which must never be set up.

const { PostHog, fetch } = vi.hoisted(() => ({
  PostHog: vi.fn(),
  fetch: vi.fn(),
}));

vi.mock("posthog-node", async (importOriginal) => {
  const actual = await importOriginal<typeof import("posthog-node")>();

  return {
    ...actual,
    PostHog: PostHog.mockImplementation(function (...args: any[]) {
      return new (actual.PostHog as any)(...args);
    }),
  };
});

// Keeps the import from writing folders to disk
vi.mock("@linkwarden/filesystem", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@linkwarden/filesystem")>()),
  createFolder: vi.fn(),
  createFile: vi.fn(),
}));

vi.mock("next-i18next.config", () => ({
  i18n: { locales: ["en"] },
}));

const SECRET = "usage-analytics-self-hosted-secret";
const COOKIE = "next-auth.session-token";

let prisma: typeof import("@linkwarden/prisma").prisma;
let migrationRoute: typeof import("@/pages/api/v1/migration").default;

const createdUserIds: number[] = [];

type Request = {
  method?: string;
  query?: Record<string, unknown>;
  headers?: Record<string, string>;
  cookies?: Record<string, string>;
  body?: unknown;
};

// Calls a route the way Next.js would and waits for its response
const call = (handler: any, request: Request = {}, req?: any) =>
  new Promise<{ status: number; body: any }>((resolve, reject) => {
    const state = { status: 200, body: undefined as any };

    const res: any = {
      status(code: number) {
        state.status = code;
        return res;
      },
      setHeader: () => res,
      json(body: any) {
        state.body = body;
        resolve(state);
        return res;
      },
      end: () => {
        resolve(state);
        return res;
      },
    };

    Promise.resolve(
      handler(
        Object.assign(req ?? {}, {
          method: "GET",
          query: {},
          headers: {},
          cookies: {},
          ...request,
        }),
        res
      )
    ).catch(reject);
  });

const signedIn = async (userId: number): Promise<Request> => ({
  cookies: {
    [COOKIE]: await encode({
      token: {
        id: userId,
        sub: userId,
        sessionId: crypto.randomUUID(),
        sessionVersion: 0,
      } as JWT,
      secret: SECRET,
    }),
  },
});

describe.skipIf(!process.env.DATABASE_URL)(
  "usage analytics on a self-hosted instance",
  () => {
    beforeAll(async () => {
      vi.stubEnv("NEXTAUTH_SECRET", SECRET);
      vi.stubEnv("NEXTAUTH_URL", "http://127.0.0.1:3000/api/v1/auth");
      vi.stubEnv("NEXT_PUBLIC_DEMO", "false");
      vi.stubEnv("NEXT_PUBLIC_DISABLE_REGISTRATION", "false");
      vi.stubEnv("NEXT_PUBLIC_EMAIL_PROVIDER", "false");
      vi.stubEnv("EMAIL_FROM", "");
      vi.stubEnv("EMAIL_SERVER", "");
      vi.stubEnv("NEXT_PUBLIC_POSTHOG_KEY", "");
      vi.stubEnv("NEXT_PUBLIC_POSTHOG_HOST", "");

      // Anything posthog-node sent would go through fetch
      vi.stubGlobal("fetch", fetch);

      prisma = (await import("@linkwarden/prisma")).prisma;
      migrationRoute = (await import("@/pages/api/v1/migration")).default;
    });

    afterAll(async () => {
      if (!prisma) return;

      await prisma.user.deleteMany({ where: { id: { in: createdUserIds } } });
      await prisma.$disconnect();
      vi.unstubAllEnvs();
      vi.unstubAllGlobals();
    });

    it("never sets up PostHog or sends anything, whatever the user does", async () => {
      // Signing up is served by apps/server now
      const user = await prisma.user.create({
        data: { name: "Self Hoster", username: `selfhosted_${Date.now()}` },
      });
      const userId = user.id;
      createdUserIds.push(userId);
      expect(user.shareUsageAnalytics).toBe(true);

      const session = await signedIn(userId);

      const imported = await call(
        migrationRoute,
        { ...session, method: "POST" },
        Readable.from([
          Buffer.from(
            JSON.stringify({
              format: 1,
              data: `<!DOCTYPE NETSCAPE-Bookmark-file-1>\n<DL><p>\n<DT><A HREF="https://example.com/a">A</A>\n</DL><p>`,
            })
          ),
        ])
      );
      expect(imported.status).toBe(200);

      expect(PostHog).not.toHaveBeenCalled();
      expect(fetch).not.toHaveBeenCalled();
    });
  }
);
