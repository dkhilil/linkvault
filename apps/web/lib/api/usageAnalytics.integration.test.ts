import {
  afterAll,
  beforeAll,
  beforeEach,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { Readable } from "stream";
import crypto from "crypto";
import { encode, JWT } from "next-auth/jwt";

// Usage analytics events sent by the real API routes, against a real database
// (DATABASE_URL), with PostHog itself replaced by a mock.

const { capture } = vi.hoisted(() => ({
  capture: vi.fn(),
}));

vi.mock("posthog-node", () => ({
  PostHog: vi.fn(function () {
    return { capture };
  }),
}));

// Keeps the import from writing folders to disk
vi.mock("@linkwarden/filesystem", async (importOriginal) => ({
  ...(await importOriginal<typeof import("@linkwarden/filesystem")>()),
  createFolder: vi.fn(),
  createFile: vi.fn(),
}));

vi.mock("next-i18next.config", () => ({
  i18n: { locales: ["en"] },
}));

const SECRET = "usage-analytics-integration-secret";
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

// Calls a route the way Next.js would and collects the response
const call = async (handler: any, request: Request = {}, req?: any) => {
  const state = { status: 200, body: undefined as any };

  const res: any = {
    status(code: number) {
      state.status = code;
      return res;
    },
    setHeader: () => res,
    json(body: any) {
      state.body = body;
      return res;
    },
    end: () => res,
  };

  await handler(
    Object.assign(req ?? {}, {
      method: "GET",
      query: {},
      headers: {},
      cookies: {},
      ...request,
    }),
    res
  );

  return state;
};

const createUser = async (shareUsageAnalytics = true) => {
  const suffix = `${Date.now()}_${Math.random().toString(16).slice(2)}`;
  const user = await prisma.user.create({
    data: {
      username: `usage_analytics_${suffix}`,
      email: `usage_analytics_${suffix}@example.com`,
      name: "Private Name",
      shareUsageAnalytics,
    },
  });

  createdUserIds.push(user.id);
  return user;
};

// The cookie next-auth gives a browser that signed in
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

const events = () => capture.mock.calls.map(([event]) => event);

// None of what users save or type may end up in an event
const expectNoUserContent = (...values: string[]) => {
  const sent = JSON.stringify(capture.mock.calls);

  for (const value of values) expect(sent).not.toContain(value);
};

describe.skipIf(!process.env.DATABASE_URL)(
  "usage analytics with a real database",
  () => {
    beforeAll(async () => {
      // Read when the routes load
      vi.stubEnv("NEXTAUTH_SECRET", SECRET);
      vi.stubEnv("NEXTAUTH_URL", "http://127.0.0.1:3000/api/v1/auth");
      vi.stubEnv("NEXT_PUBLIC_DEMO", "false");
      vi.stubEnv("NEXT_PUBLIC_DISABLE_REGISTRATION", "false");
      vi.stubEnv("NEXT_PUBLIC_EMAIL_PROVIDER", "false");
      vi.stubEnv("EMAIL_FROM", "");
      vi.stubEnv("EMAIL_SERVER", "");
      vi.stubEnv("POSTHOG_KEY", "phc_test");
      vi.stubEnv("POSTHOG_HOST", "https://eu.i.posthog.com");

      prisma = (await import("@linkwarden/prisma")).prisma;
      migrationRoute = (await import("@/pages/api/v1/migration")).default;
    });

    beforeEach(() => {
      capture.mockClear();
    });

    afterAll(async () => {
      if (!prisma) return;

      await prisma.user.deleteMany({ where: { id: { in: createdUserIds } } });
      await prisma.$disconnect();
      vi.unstubAllEnvs();
    });

    describe("POST /api/v1/migration", () => {
      const importRequest = (body: unknown) =>
        Readable.from([Buffer.from(JSON.stringify(body))]);

      it("records the import format, but not the imported bookmarks", async () => {
        const user = await createUser();

        const imported = await call(
          migrationRoute,
          { ...(await signedIn(user.id)), method: "POST" },
          importRequest({
            format: 1,
            data: `<!DOCTYPE NETSCAPE-Bookmark-file-1>
<DL><p>
  <DT><H3>Taxes</H3>
  <DL><p>
    <DT><A HREF="https://example.com/imported-secret">Imported secret</A>
  </DL><p>
</DL><p>`,
          })
        );
        expect(imported.status).toBe(200);

        expect(events()).toEqual([
          {
            distinctId: String(user.id),
            event: "bookmarks_imported",
            properties: { format: "htmlFile", platform: "web" },
          },
        ]);
        expectNoUserContent("imported-secret", "Imported secret", "Taxes");
      });

      it("records nothing for an import that failed", async () => {
        const user = await createUser();

        const rejected = await call(
          migrationRoute,
          { ...(await signedIn(user.id)), method: "POST" },
          Readable.from([Buffer.from("{not json")])
        );
        expect(rejected.status).toBe(400);

        expect(capture).not.toHaveBeenCalled();
      });
    });

    it("turns usage analytics on for new accounts", async () => {
      const user = await prisma.user.create({
        data: { username: `default_${Date.now()}` },
      });
      createdUserIds.push(user.id);

      expect(user.shareUsageAnalytics).toBe(true);
    });
  }
);
