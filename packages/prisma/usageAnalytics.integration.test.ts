import { afterAll, describe, expect, it } from "vitest";
import { prisma } from "@linkwarden/prisma";

// Usage analytics defaults, against a real database (DATABASE_URL). The
// events the API sends are tested with the Go handlers in apps/server.

const createdUserIds: number[] = [];

describe.skipIf(!process.env.DATABASE_URL)(
  "usage analytics with a real database",
  () => {
    afterAll(async () => {
      await prisma.user.deleteMany({ where: { id: { in: createdUserIds } } });
      await prisma.$disconnect();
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
