import { PrismaClient } from "@prisma/client";
import { expect, test } from "../../index";
import {
  completeVerification,
  credentialsLogin,
  currentUser,
  followEmailLink,
  messagesTo,
  newActor,
  register,
  requestEmailLink,
  uniqueEmail,
  verificationFrom,
  waitForMessage,
} from "../../support/accounts";

// Someone registers an email they don't own with their own password, then
// waits for the real owner to verify it (GHSA-6754-3359-35f4). Whatever the
// owner does, the stranger's password must never open an account the owner uses.

const attackerPassword = "AttackerPw1!";
const victimPassword = "VictimsOwnPw9";

const maybeMessage = (email: string, previous: number) =>
  waitForMessage(email, previous).catch(() => undefined);

async function preRegister(email: string) {
  const attacker = await newActor();
  expect(
    (await register(attacker, { email, password: attackerPassword })).ok()
  ).toBe(true);
  return attacker;
}

async function expectAttackerLockedOut(email: string) {
  const attacker = await newActor();
  expect(
    await credentialsLogin(attacker, email, attackerPassword)
  ).not.toBeNull();
  expect((await currentUser(attacker)).status).toBe(401);
}

test.describe("Account pre-hijacking", { tag: "@prehijack" }, () => {
  test("A magic-link sign-in doesn't verify an account someone else registered", async () => {
    const email = uniqueEmail("magic-link");
    await preRegister(email);

    const victim = await newActor();
    await requestEmailLink(victim, "email", email);

    const message = await maybeMessage(email, 0);
    const link = message && verificationFrom(message).link;
    if (link) await followEmailLink(victim, link);

    await expectAttackerLockedOut(email);
  });

  test("Typing your own password for a pre-registered email doesn't start verification", async ({
    page,
    loginPage,
  }) => {
    const email = uniqueEmail("login-funnel");
    await preRegister(email);

    await loginPage.goto();
    await loginPage.usernameInput.fill(email);
    await loginPage.passwordInput.fill(victimPassword);
    await loginPage.submitLoginButton.click();

    await expect(page.getByText("Invalid credentials.")).toBeVisible();
    await page.waitForTimeout(2000);
    expect(new URL(page.url()).pathname).toBe("/login");
    expect(messagesTo(email)).toHaveLength(0);
  });

  test("Acting on a verification email you didn't ask for doesn't hand over the account", async () => {
    const email = uniqueEmail("unsolicited");
    const attacker = await preRegister(email);
    await attacker.post("/api/v1/auth/request-verification-email", {
      data: { email },
    });

    const victim = await newActor();
    const { code, link } = verificationFrom(await waitForMessage(email, 0));
    if (link) await followEmailLink(victim, link);
    if (code)
      expect(
        await credentialsLogin(victim, email, victimPassword, code)
      ).not.toBeNull();

    await expectAttackerLockedOut(email);
  });

  test("The mobile app can't log into a pre-registered account from the email alone", async () => {
    const email = uniqueEmail("mobile-link");
    const attacker = await preRegister(email);
    await attacker.post("/api/v1/auth/request-verification-email", {
      data: { email },
    });

    const victim = await newActor();
    const { code, link } = verificationFrom(await waitForMessage(email, 0));

    const session = link
      ? await victim.post("/api/v1/auth/verify-email-token", {
          data: { token: new URL(link).searchParams.get("token"), email },
        })
      : await victim.post("/api/v1/session", {
          data: { username: email, password: victimPassword, code },
        });

    expect(session.status()).not.toBe(200);
    await expectAttackerLockedOut(email);
  });

  test("Resetting the password takes a pre-registered account back", async () => {
    const email = uniqueEmail("reset");
    await preRegister(email);

    const victim = await newActor();
    expect(
      (
        await victim.post("/api/v1/auth/forgot-password", { data: { email } })
      ).ok()
    ).toBe(true);
    const token = (await waitForMessage(email, 0)).match(
      /reset-password\?token=([0-9a-f]+)/
    )?.[1];
    expect(
      (
        await victim.post("/api/v1/auth/reset-password", {
          data: { token, password: victimPassword },
        })
      ).ok()
    ).toBe(true);

    const before = messagesTo(email).length;
    await victim.post("/api/v1/auth/request-verification-email", {
      data: { email },
    });
    expect(
      await completeVerification(
        victim,
        email,
        victimPassword,
        await waitForMessage(email, before)
      )
    ).toBeNull();

    expect((await currentUser(victim)).body.response.email).toBe(email);
    await expectAttackerLockedOut(email);
  });
});

test.describe("Code lockouts", { tag: "@prehijack" }, () => {
  test.skip(
    !process.env.DATABASE_URL,
    "Needs DATABASE_URL to skip the resend cooldown"
  );

  const prisma = new PrismaClient();
  test.afterAll(() => prisma.$disconnect());

  test("Wrong codes from whoever registered the address don't lock out the owner after a password reset", async () => {
    const email = uniqueEmail("reset-lockout");
    const attacker = await preRegister(email);

    expect(await credentialsLogin(attacker, email, attackerPassword)).toBe(
      "Email not verified."
    );
    const { code } = verificationFrom(await waitForMessage(email, 0));
    const wrong = code === "000000" ? "000001" : "000000";
    for (let i = 0; i < 10; i++)
      await credentialsLogin(attacker, email, attackerPassword, wrong);

    const victim = await newActor();
    await victim.post("/api/v1/auth/forgot-password", { data: { email } });
    const token = (await waitForMessage(email, 1)).match(
      /reset-password\?token=([0-9a-f]+)/
    )?.[1];
    expect(
      (
        await victim.post("/api/v1/auth/reset-password", {
          data: { token, password: victimPassword },
        })
      ).ok()
    ).toBe(true);

    // Dates any stored code two minutes back, so only the attempt limit applies
    await prisma.emailVerificationCode.updateMany({
      where: { identifier: email },
      data: { expires: new Date(Date.now() + 18 * 60 * 1000) },
    });

    const before = messagesTo(email).length;
    expect(await credentialsLogin(victim, email, victimPassword)).toBe(
      "Email not verified."
    );
    expect(
      await completeVerification(
        victim,
        email,
        victimPassword,
        await waitForMessage(email, before)
      )
    ).toBeNull();
    await expectAttackerLockedOut(email);
  });
});
