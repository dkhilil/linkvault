import { expect, test } from "../../index";
import {
  completeVerification,
  credentialsLogin,
  currentUser,
  messagesTo,
  newActor,
  register,
  uniqueEmail,
  waitForMessage,
} from "../../support/accounts";

const password = "OldPassw0rd!";
const newPassword = "NewPassw0rd!";

// A verified password account, signed in on the web by verifying it
async function verifiedAccount(email: string) {
  const web = await newActor();
  await register(web, { email, password });
  await web.post("/api/v1/auth/request-verification-email", {
    data: { email },
  });
  expect(
    await completeVerification(
      web,
      email,
      password,
      await waitForMessage(email, 0)
    )
  ).toBeNull();

  return web;
}

test.describe("Session revocation", { tag: "@sessions" }, () => {
  test("Resetting the password signs out every session and access token", async () => {
    const email = uniqueEmail("reset-revokes");
    const web = await verifiedAccount(email);
    expect((await currentUser(web)).status).toBe(200);

    const app = await newActor();
    const session = await app.post("/api/v1/session", {
      data: { username: email, password },
    });
    expect(session.ok()).toBe(true);
    const appSession = (await session.json()).response.token;

    const created = await web.post("/api/v1/tokens", {
      data: { name: "e2e-key", expires: 4 },
    });
    expect(created.ok()).toBe(true);
    const apiKey = (await created.json()).response.secretKey;

    const before = messagesTo(email).length;
    const owner = await newActor();
    expect(
      (
        await owner.post("/api/v1/auth/forgot-password", { data: { email } })
      ).ok()
    ).toBe(true);
    const token = (await waitForMessage(email, before)).match(
      /reset-password\?token=([0-9a-f]+)/
    )?.[1];
    expect(
      (
        await owner.post("/api/v1/auth/reset-password", {
          data: { token, password: newPassword },
        })
      ).ok()
    ).toBe(true);

    expect((await currentUser(web)).status).toBe(401);
    for (const bearer of [appSession, apiKey]) {
      const me = await app.get("/api/v1/users/me", {
        headers: { Authorization: `Bearer ${bearer}` },
      });
      expect(me.status()).toBe(401);
    }

    // The new password works on the web and in the app
    expect(
      await credentialsLogin(await newActor(), email, newPassword)
    ).toBeNull();
    const newSession = await app.post("/api/v1/session", {
      data: { username: email, password: newPassword },
    });
    expect(newSession.ok()).toBe(true);
  });
});
