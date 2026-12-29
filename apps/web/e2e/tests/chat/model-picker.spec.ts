import { APIRequestContext, Page } from "@playwright/test";
import { expect, test } from "../../index";
import { auth, createUser, TestUser } from "@/e2e/data/api";
import { login } from "@/e2e/support/chat";

// The administrator is TEST_USERNAME, created first by "setup public" (see
// playwright.config.ts). The model sink serves the recorded DeepInfra list
// (support/model-sink.mjs); with CHAT_MODEL unset the default is
// Qwen/Qwen4-35B-A3B.
const DEFAULT_MODEL = "Qwen/Qwen4-35B-A3B";

async function adminSession(request: APIRequestContext): Promise<TestUser> {
  const username = process.env.TEST_USERNAME || "";
  const session = await request.post("/api/v1/session", {
    data: { username, password: process.env.TEST_PASSWORD },
  });
  expect(session.ok()).toBeTruthy();
  const { response } = await session.json();
  return { id: 0, username, token: response.token };
}

// Back to the server's defaults, so the test can run again.
async function resetModels(request: APIRequestContext, admin: TestUser) {
  for (const kind of ["chat", "rerank"]) {
    const reset = await request.put("/api/v1/chat/models", {
      headers: auth(admin),
      data: { kind, model: null },
    });
    expect(reset.ok()).toBeTruthy();
  }
}

const answering = (page: Page) =>
  page.getByRole("region", { name: "Answering Model" });

test.describe("Chat models", () => {
  test("the administrator searches, filters by price and picks the answering model, kept after a reload", async ({
    page,
    request,
  }) => {
    const admin = await adminSession(request);
    await resetModels(request, admin);

    await page.goto("/login");
    await page.getByTestId("username-input").fill(admin.username);
    await page
      .getByTestId("password-input")
      .fill(process.env.TEST_PASSWORD || "");
    await page.getByTestId("submit-login-button").click();
    await expect(page.getByTestId("dashboard-wrapper")).toBeVisible();

    await page.goto("/admin/user-administration");
    await page.getByRole("link", { name: "Chat Models" }).click();
    await expect(page).toHaveURL(/\/admin\/chat-models$/);

    const section = answering(page);
    const inUse = page.getByTestId("chat-model-in-use");
    await expect(inUse).toContainText(`In use: ${DEFAULT_MODEL}`);
    await expect(inUse).toContainText("(server default)");
    // The model's prices, context size and tags
    await expect(inUse).toContainText(
      "Output $0.36 / 1M · Input $0.06 / 1M · 1M context"
    );
    await expect(section.getByLabel("Works with LinkVault")).toBeChecked();

    const picker = section.getByRole("combobox", { name: "Answering Model" });
    const options = page
      .getByRole("listbox", { name: "Answering Model" })
      .getByRole("option");

    // Typing filters the list; models LinkVault can't use stay out.
    await picker.fill("ai/");
    await expect(options).toHaveText([
      /deepseek-ai\/DeepSeek-V4-Flash\s*Output \$0\.18 \/ 1M/,
      /moonshotai\/Kimi-K3\.1-Pro\s*Output \$10\.00 \/ 1M/,
    ]);
    await page.keyboard.press("Escape");

    // At most $1.00 of output per million tokens
    await section.getByLabel("Output ≤").check();
    await expect(section.getByLabel("Highest price per million")).toHaveValue(
      "1.00"
    );
    await picker.fill("ai/");
    await expect(options).toHaveText([/deepseek-ai\/DeepSeek-V4-Flash/]);

    await page.screenshot({ path: test.info().outputPath("model-picker.png") });

    const saved = page.waitForResponse(
      (res) =>
        res.url().endsWith("/api/v1/chat/models") &&
        res.request().method() === "PUT"
    );
    await options.first().click();
    expect((await saved).ok()).toBeTruthy();
    await expect(inUse).toContainText(
      "In use: deepseek-ai/DeepSeek-V4-Flash (chosen here)"
    );
    await expect(inUse).toContainText("Output $0.18 / 1M · Input $0.09 / 1M");

    await page.reload();
    await expect(inUse).toContainText(
      "In use: deepseek-ai/DeepSeek-V4-Flash (chosen here)"
    );
    await expect(section).toContainText("deepseek-ai/DeepSeek-V4-Flash");

    await inUse
      .getByRole("button", { name: `Reset to the default (${DEFAULT_MODEL})` })
      .click();
    await expect(inUse).toContainText(
      `In use: ${DEFAULT_MODEL} (server default)`
    );
  });

  test("another user doesn't get the chat models", async ({
    page,
    request,
  }) => {
    const user = await createUser(request, "chat-models");
    const listed = await request.get("/api/v1/chat/models", {
      headers: auth(user),
    });
    expect(listed.status()).toBe(403);

    await login(page, user);
    await page.goto("/admin/chat-models");
    await expect(page).toHaveURL(/\/dashboard$/);
    await expect(answering(page)).toHaveCount(0);
    await expect(page.getByRole("link", { name: "Chat Models" })).toHaveCount(
      0
    );
  });
});
