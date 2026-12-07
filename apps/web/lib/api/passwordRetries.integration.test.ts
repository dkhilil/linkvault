import { afterAll, afterEach, beforeAll, describe, expect, it } from "vitest";
import bcrypt from "bcrypt";

// Resetting the password and the shared password retry count, against a real
// database (DATABASE_URL). The count itself (logging in and the in-app
// password prompts) is served by apps/server and tested there.

let prisma: typeof import("@linkwarden/prisma").prisma;
let resetPassword: typeof import("@/pages/api/v1/auth/reset-password").default;

const password = "Corr3ct-horse";
const createdIds: number[] = [];

const uniqueName = (label: string) =>
  `${label}-${Date.now().toString(36)}${Math.random()
    .toString(36)
    .slice(2, 7)}`;

const createUser = async (label: string, passwordRetries = 0) => {
  const username = uniqueName(label);
  const user = await prisma.user.create({
    data: {
      username,
      email: `${username}@lab.test`,
      name: label,
      password: bcrypt.hashSync(password, 4),
      passwordRetries,
      passwordRetryAt: passwordRetries ? new Date() : null,
    },
  });
  createdIds.push(user.id);
  return user;
};

const stored = (id: number) =>
  prisma.user.findUniqueOrThrow({
    where: { id },
    select: { password: true, passwordRetries: true, passwordRetryAt: true },
  });

const mockResponse = () => {
  const state = { statusCode: 200, jsonBody: undefined as any };
  const res = {
    status(code: number) {
      state.statusCode = code;
      return res;
    },
    json(body: any) {
      state.jsonBody = body;
      return res;
    },
  };
  return { res: res as any, state };
};

const reset = async (email: string, newPassword: string) => {
  const token = `retries-${uniqueName("token")}`;
  await prisma.passwordResetToken.create({
    data: {
      identifier: email,
      token,
      expires: new Date(Date.now() + 60 * 60 * 1000),
    },
  });

  const { res, state } = mockResponse();
  await resetPassword(
    { method: "POST", body: { token, password: newPassword } } as any,
    res
  );
  return state;
};

describe.skipIf(!process.env.DATABASE_URL)(
  "resetting the password with a real database",
  () => {
    beforeAll(async () => {
      prisma = (await import("@linkwarden/prisma")).prisma;
      resetPassword = (await import("@/pages/api/v1/auth/reset-password"))
        .default;
    });

    afterEach(async () => {
      const ids = createdIds.splice(0, createdIds.length);
      await prisma.passwordResetToken.deleteMany({
        where: { token: { startsWith: "retries-" } },
      });
      await prisma.user.deleteMany({ where: { id: { in: ids } } });
    });

    afterAll(async () => {
      await prisma.$disconnect();
    });

    it("sets the new password", async () => {
      const user = await createUser("reset");

      const state = await reset(user.email!, "R3set-password");

      expect(state.statusCode).toBe(200);
      const after = await stored(user.id);
      expect(bcrypt.compareSync("R3set-password", after.password!)).toBe(true);
    });

    it("starts the count over", async () => {
      // 15 wrong passwords, the most before each attempt has to wait
      const user = await createUser("reset-count", 15);

      const state = await reset(user.email!, "R3set-password");

      expect(state.statusCode).toBe(200);
      const after = await stored(user.id);
      expect(after.passwordRetries).toBe(0);
      expect(after.passwordRetryAt).toBeNull();
    });
  }
);
