import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import handler from "./verify-email";
import { prisma } from "@linkwarden/prisma";
import { randomBytes } from "crypto";

// A small in-memory stand-in for the tables this flow touches, so the tests
// can follow a token from the request that issues it to the one that uses it.
const db = vi.hoisted(() => ({
  users: [] as any[],
  tokens: [] as any[],
}));

vi.mock("@linkwarden/prisma", () => {
  const matches = (row: any, where: any = {}) =>
    Object.entries(where).every(([key, value]: [string, any]) =>
      value?.gt ? row[key] > value.gt : row[key] === value
    );

  const prisma: any = {
    user: {
      findFirst: vi.fn(
        async ({ where }: any) =>
          db.users.find((u) => matches(u, where)) || null
      ),
      update: vi.fn(async ({ where, data }: any) => {
        const user = db.users.find((u) => matches(u, where));
        if (!user) throw new Error("Record to update not found.");
        return Object.assign(user, data);
      }),
    },
    verificationToken: {
      create: vi.fn(async ({ data }: any) => {
        db.tokens.push({ ...data });
        return data;
      }),
      findFirst: vi.fn(
        async ({ where }: any) =>
          db.tokens.find((t) => matches(t, where)) || null
      ),
      delete: vi.fn(async ({ where }: any) => {
        const token = db.tokens.find((t) => matches(t, where));
        if (!token) throw new Error("Record to delete does not exist.");
        db.tokens = db.tokens.filter((t) => t !== token);
        return token;
      }),
      deleteMany: vi.fn(async ({ where }: any) => {
        const count = db.tokens.filter((t) => matches(t, where)).length;
        db.tokens = db.tokens.filter((t) => !matches(t, where));
        return { count };
      }),
    },
  };
  prisma.$transaction = vi.fn((fn: any) => fn(prisma));

  return { prisma };
});

const createMockResponse = () => {
  const state = {
    statusCode: 200,
    jsonBody: undefined as any,
  };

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

const verify = async (token: string) => {
  const { res, state } = createMockResponse();
  await handler({ method: "POST", query: { token } } as any, res);
  return state;
};

// What changing the email in the account settings (apps/server) records: the
// pending address, and a token for the account's current email that replaces
// any earlier one. The token is emailed to the new address; `sent` keeps the
// latest token per address.
const sent = new Map<string, string>();

const requestEmailChange = async (oldEmail: string, newEmail: string) => {
  const token = randomBytes(32).toString("hex");
  await prisma.user.update({
    where: { email: oldEmail },
    data: { unverifiedNewEmail: newEmail.toLowerCase() },
  });
  await prisma.verificationToken.deleteMany({
    where: { identifier: oldEmail },
  });
  await prisma.verificationToken.create({
    data: {
      identifier: oldEmail,
      token,
      expires: new Date(Date.now() + 24 * 3600 * 1000),
    },
  });
  sent.set(newEmail, token);
};

const tokenSentTo = (to: string) => sent.get(to) as string;

const owner = "owner@example.com";
const controlled = "controlled@example.com";
const victim = "victim@example.com";

describe("/api/v1/auth/verify-email", () => {
  beforeEach(() => {
    vi.stubEnv("BASE_URL", "http://localhost:3000");
    vi.stubEnv("NEXT_PUBLIC_DEMO", "");

    db.users = [
      {
        id: 1,
        email: owner,
        emailVerified: new Date(),
        unverifiedNewEmail: null,
      },
    ];
    db.tokens = [];
  });

  afterEach(() => {
    vi.unstubAllEnvs();
    vi.clearAllMocks();
  });

  it("changes the email to the address the token was sent to", async () => {
    await requestEmailChange(owner, controlled);

    const state = await verify(tokenSentTo(controlled));

    expect(state.statusCode).toBe(200);
    expect(db.users[0].email).toBe(controlled);
    expect(db.users[0].unverifiedNewEmail).toBeNull();
    expect(db.tokens).toHaveLength(0);
  });

  it("changes the email of an account stored with capitals", async () => {
    // Older accounts can have their email stored with capitals
    db.users[0].email = "Owner@Example.com";

    await requestEmailChange("Owner@Example.com", controlled);

    const state = await verify(tokenSentTo(controlled));

    expect(state.statusCode).toBe(200);
    expect(db.users[0].email).toBe(controlled);
    expect(db.users[0].unverifiedNewEmail).toBeNull();
    expect(db.tokens).toHaveLength(0);
  });

  it("rejects an unknown token", async () => {
    await requestEmailChange(owner, controlled);

    const state = await verify("not-a-real-token");

    expect(state.statusCode).toBe(400);
    expect(db.users[0].email).toBe(owner);
  });

  it("rejects an expired token", async () => {
    await requestEmailChange(owner, controlled);
    db.tokens[0].expires = new Date(Date.now() - 1000);

    const state = await verify(tokenSentTo(controlled));

    expect(state.statusCode).toBe(400);
    expect(db.users[0].email).toBe(owner);
  });

  it("rejects the change when the new email is already in use", async () => {
    await requestEmailChange(owner, controlled);
    db.users.push({ id: 2, email: controlled });

    const state = await verify(tokenSentTo(controlled));

    expect(state.statusCode).toBe(400);
    expect(db.users[0].email).toBe(owner);
  });

  it("does not let a token sent to one address verify a later address", async () => {
    await requestEmailChange(owner, controlled);
    const firstToken = tokenSentTo(controlled);
    await requestEmailChange(owner, victim);

    const state = await verify(firstToken);

    expect(state.statusCode).toBe(400);
    expect(db.users[0].email).toBe(owner);
    expect(db.users[0].unverifiedNewEmail).toBe(victim);
  });

  it("still accepts the token from the latest request", async () => {
    await requestEmailChange(owner, controlled);
    await requestEmailChange(owner, victim);

    const state = await verify(tokenSentTo(victim));

    expect(state.statusCode).toBe(200);
    expect(db.users[0].email).toBe(victim);
  });

  it("rejects a token replaced by a newer request while it is being used", async () => {
    await requestEmailChange(owner, controlled);
    const firstToken = tokenSentTo(controlled);

    // A second request lands after the token is looked up but before the
    // pending email is read.
    vi.mocked(prisma.user.findFirst).mockImplementationOnce((async (
      args: any
    ) => {
      await requestEmailChange(owner, victim);
      return db.users.find((u) => u.email === args.where.email);
    }) as any);

    const state = await verify(firstToken);

    expect(state.statusCode).toBe(400);
    expect(db.users[0].email).toBe(owner);
  });
});
