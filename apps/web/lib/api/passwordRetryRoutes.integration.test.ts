import {
  afterAll,
  afterEach,
  beforeAll,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import bcrypt from "bcrypt";

// Password attempts through the real API routes still served by Next.js (the
// settings prompts and deleting the account), against a real database
// (DATABASE_URL). Logging in is served by apps/server and tested there.

vi.mock("next-i18next.config", () => ({
  i18n: { locales: ["en"] },
}));

vi.mock("@linkwarden/filesystem", () => ({
  createFile: vi.fn(),
  createFolder: vi.fn(),
  removeFile: vi.fn(),
  removeFolder: vi.fn(),
}));

vi.mock("@linkwarden/lib/meilisearchClient", () => ({
  meiliClient: null,
}));

vi.mock("@linkwarden/lib/transporter", () => ({
  default: { sendMail: vi.fn() },
}));

vi.mock("@/lib/api/sendChangeEmailVerificationRequest", () => ({
  default: vi.fn(),
}));

const SECRET = "password-retry-routes-secret";
const COOKIE = "next-auth.session-token";
const PASSWORD = "Corr3ct-horse";
const NEW_PASSWORD = "N3w-battery-staple";

const waitMessage =
  /^Too many incorrect passwords\. Please try again in \d+ seconds?\.$/;

let prisma: typeof import("@linkwarden/prisma").prisma;
let userRoute: typeof import("@/pages/api/v1/users/[id]").default;
let verifyToken: typeof import("./verifyToken").default;
let createSession: typeof import("./testing/createSession").default;
let sendChangeEmailVerificationRequest: typeof import("@/lib/api/sendChangeEmailVerificationRequest").default;

const createdUserIds: number[] = [];

type Request = {
  method?: string;
  query?: Record<string, unknown>;
  headers?: Record<string, string>;
  cookies?: Record<string, string>;
  body?: unknown;
};

// Calls a route the way Next.js would and collects the response
const call = async (handler: any, request: Request = {}) => {
  const headers: Record<string, any> = {};
  const state = { status: 200, body: undefined as any };

  const res: any = {
    status(code: number) {
      state.status = code;
      return res;
    },
    getHeader: (name: string) => headers[name.toLowerCase()],
    setHeader(name: string, value: any) {
      headers[name.toLowerCase()] = value;
      return res;
    },
    json(body: any) {
      state.body = body;
      return res;
    },
    send(body: any) {
      state.body = body;
      return res;
    },
    end: () => res,
  };

  await handler(
    {
      method: "GET",
      query: {},
      headers: {},
      cookies: {},
      ...request,
    },
    res
  );

  const setCookies: string[] = [].concat(headers["set-cookie"] ?? []);
  return { ...state, headers, setCookies };
};

const hasSessionCookie = (setCookies: string[]) =>
  setCookies.some(
    (header) => header.startsWith(`${COOKIE}=`) && !/max-age=0/i.test(header)
  );

const createUser = async (label: string) => {
  const username = `${label}-${Date.now().toString(36)}${Math.random()
    .toString(36)
    .slice(2, 7)}`;
  const user = await prisma.user.create({
    data: {
      username,
      email: `${username}@lab.test`,
      emailVerified: new Date(),
      name: label,
      password: bcrypt.hashSync(PASSWORD, 4),
    },
  });
  createdUserIds.push(user.id);
  return user;
};

const bearer = async (userId: number) => ({
  authorization: `Bearer ${
    ((await createSession(userId, "Tests")).response as { token: string }).token
  }`,
});

const putUser = async (
  user: { id: number; username: string | null; email: string | null },
  changes: Record<string, unknown>
) =>
  call(userRoute, {
    method: "PUT",
    query: { id: String(user.id) },
    headers: await bearer(user.id),
    body: { username: user.username, email: user.email, ...changes },
  });

const deleteUser = async (user: { id: number }, password?: string) =>
  call(userRoute, {
    method: "DELETE",
    query: { id: String(user.id) },
    headers: await bearer(user.id),
    body: { password },
  });

// Wrong passwords count the same wherever they're typed, so the delete
// account prompt is as good a way as any to use up the 15 tries
const failPrompts = async (user: { id: number }, count: number) => {
  for (let i = 0; i < count; i++)
    expect((await deleteUser(user, `wrong-password-${i}`)).status).toBe(401);
};

describe.skipIf(!process.env.DATABASE_URL)(
  "password retries through the API routes",
  () => {
    beforeAll(async () => {
      // Read when the routes load
      vi.stubEnv("NEXTAUTH_SECRET", SECRET);
      vi.stubEnv("NEXTAUTH_URL", "http://127.0.0.1:3000/api/v1/auth");
      vi.stubEnv("NEXT_PUBLIC_DEMO", "false");
      vi.stubEnv("EMAIL_FROM", "");
      vi.stubEnv("EMAIL_SERVER", "");

      prisma = (await import("@linkwarden/prisma")).prisma;
      userRoute = (await import("@/pages/api/v1/users/[id]")).default;
      verifyToken = (await import("./verifyToken")).default;
      createSession = (await import("./testing/createSession")).default;
      sendChangeEmailVerificationRequest = (
        await import("@/lib/api/sendChangeEmailVerificationRequest")
      ).default;
    });

    afterEach(() => {
      vi.restoreAllMocks();
      vi.mocked(sendChangeEmailVerificationRequest).mockClear();
    });

    afterAll(async () => {
      if (!prisma) return;

      await prisma.user.deleteMany({ where: { id: { in: createdUserIds } } });
      await prisma.$disconnect();
      vi.unstubAllEnvs();
    });

    // These hold before and after the limit existed: nobody who gets their
    // password right within 15 tries should notice it
    describe("for people who mistype now and then", () => {
      it("changing the password checks the old one", async () => {
        const user = await createUser("change-typos");

        const wrong = await putUser(user, {
          oldPassword: "wrong-password",
          newPassword: NEW_PASSWORD,
        });
        expect(wrong).toMatchObject({
          status: 400,
          body: { response: "Old password is incorrect." },
        });

        const right = await putUser(user, {
          oldPassword: PASSWORD,
          newPassword: NEW_PASSWORD,
        });
        expect(right.status).toBe(200);
        expect(
          bcrypt.compareSync(
            NEW_PASSWORD,
            (await prisma.user.findUniqueOrThrow({ where: { id: user.id } }))
              .password!
          )
        ).toBe(true);
      });

      it("changing the email checks the password and sends the confirmation", async () => {
        const user = await createUser("email-typos");
        const newEmail = `new-${user.email}`;

        const wrong = await putUser(user, {
          email: newEmail,
          password: "wrong-password",
        });
        expect(wrong).toMatchObject({
          status: 400,
          body: { response: "Password is incorrect." },
        });
        expect(sendChangeEmailVerificationRequest).not.toHaveBeenCalled();

        const right = await putUser(user, {
          email: newEmail,
          password: PASSWORD,
        });
        expect(right.status).toBe(200);
        expect(sendChangeEmailVerificationRequest).toHaveBeenCalledWith(
          user.email,
          newEmail,
          user.name
        );
      });

      it("deleting the account works on the right password after a few wrong ones", async () => {
        const user = await createUser("delete-typos");

        for (let i = 0; i < 3; i++)
          expect(await deleteUser(user, `wrong-password-${i}`)).toMatchObject({
            status: 401,
            body: { response: "Invalid credentials." },
          });

        expect((await deleteUser(user, PASSWORD)).status).toBe(200);
        expect(
          await prisma.user.findUnique({ where: { id: user.id } })
        ).toBeNull();
      });
    });

    describe("after 15 wrong passwords", () => {
      it("changing the password answers 429 and saves nothing else from the request", async () => {
        const user = await createUser("change-throttled");
        const sessionsBefore = await bearer(user.id);
        await failPrompts(user, 15);

        const result = await call(userRoute, {
          method: "PUT",
          query: { id: String(user.id) },
          headers: sessionsBefore,
          body: {
            username: user.username,
            email: user.email,
            name: "Renamed",
            oldPassword: PASSWORD,
            newPassword: NEW_PASSWORD,
          },
        });

        expect(result.status).toBe(429);
        expect(result.body.response).toMatch(waitMessage);
        expect(hasSessionCookie(result.setCookies)).toBe(false);

        const after = await prisma.user.findUniqueOrThrow({
          where: { id: user.id },
        });
        expect(after.name).toBe(user.name);
        expect(after.sessionVersion).toBe(user.sessionVersion);
        expect(bcrypt.compareSync(PASSWORD, after.password!)).toBe(true);

        // The session that sent it still works (what GET /api/v1/users/me checks)
        expect(
          typeof (await verifyToken({
            req: { headers: sessionsBefore, cookies: {} } as any,
          }))
        ).not.toBe("string");
      });

      it("changing the email answers 429 and sends no confirmation", async () => {
        const user = await createUser("email-throttled");
        await failPrompts(user, 15);

        const result = await putUser(user, {
          email: `new-${user.email}`,
          password: PASSWORD,
        });

        expect(result.status).toBe(429);
        expect(result.body.response).toMatch(waitMessage);
        expect(sendChangeEmailVerificationRequest).not.toHaveBeenCalled();
        expect(
          (await prisma.user.findUniqueOrThrow({ where: { id: user.id } }))
            .email
        ).toBe(user.email);
      });

      it("deleting the account answers 429 and keeps the account and its collections", async () => {
        const user = await createUser("delete-throttled");
        const collection = await prisma.collection.create({
          data: { name: "Keep me", ownerId: user.id, createdById: user.id },
        });
        await failPrompts(user, 15);

        const result = await deleteUser(user, PASSWORD);

        expect(result.status).toBe(429);
        expect(result.body.response).toMatch(waitMessage);
        expect(
          await prisma.user.findUnique({ where: { id: user.id } })
        ).not.toBeNull();
        expect(
          await prisma.collection.findUnique({ where: { id: collection.id } })
        ).not.toBeNull();
      });
    });
  }
);
