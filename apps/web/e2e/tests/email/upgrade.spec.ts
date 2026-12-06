import { PrismaClient } from "@prisma/client";
import { createHash, randomBytes } from "crypto";
import { expect, test } from "../../index";
import {
  completeVerification,
  credentialsLogin,
  currentUser,
  newActor,
  register,
  uniqueEmail,
  waitForMessage,
} from "../../support/accounts";

const password = "E2ePassw0rd!";

// Instances upgraded from v2.16 or older can still hold email-link tokens,
// stored the NextAuth way (a hash of the token and NEXTAUTH_SECRET), and people
// can still have emails with links to /auth/verify or /api/v1/auth/callback/email,
// which no longer exist.
test.describe(
  "Email links from before the upgrade",
  { tag: "@email-upgrade" },
  () => {
    test.skip(
      !process.env.DATABASE_URL || !process.env.NEXTAUTH_SECRET,
      "Needs DATABASE_URL and the server's NEXTAUTH_SECRET to store old tokens"
    );

    const prisma = new PrismaClient();
    test.afterAll(() => prisma.$disconnect());

    // Returns the query string an old email link carried
    async function oldEmailLink(email: string) {
      const token = randomBytes(32).toString("hex");

      await prisma.verificationToken.create({
        data: {
          identifier: email,
          token: createHash("sha256")
            .update(`${token}${process.env.NEXTAUTH_SECRET}`)
            .digest("hex"),
          expires: new Date(Date.now() + 20 * 60 * 1000),
        },
      });

      return `token=${token}&email=${encodeURIComponent(email)}`;
    }

    test("An old verification link fails cleanly, and logging in sends a code instead", async () => {
      const actor = await newActor();
      const email = uniqueEmail("old-link");
      await register(actor, { email, password });
      const query = await oldEmailLink(email);

      for (const url of [
        `/auth/verify?${query}`,
        `/api/v1/auth/callback/email?${query}`,
      ]) {
        const response = await actor.get(url);
        expect(response.status(), url).toBeLessThan(500);
      }
      expect((await currentUser(actor)).status).toBe(401);

      expect(await credentialsLogin(actor, email, password)).toBe(
        "Email not verified."
      );
      expect(
        await completeVerification(
          actor,
          email,
          password,
          await waitForMessage(email, 0)
        )
      ).toBeNull();
    });

    test("An old token can't open an unverified password account through the invite callback", async () => {
      const email = uniqueEmail("old-token");
      await register(await newActor(), { email, password });
      const query = await oldEmailLink(email);

      const actor = await newActor();
      await actor.get(`/api/v1/auth/callback/invite?${query}`);

      expect((await currentUser(actor)).status).toBe(401);
      expect(
        (await prisma.user.findUnique({ where: { email } }))?.emailVerified
      ).toBeNull();
    });
  }
);
