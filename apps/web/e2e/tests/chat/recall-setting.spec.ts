import { Page } from "@playwright/test";
import { expect, test } from "../../index";
import { auth, createUser } from "@/e2e/data/api";
import { login } from "@/e2e/support/chat";

const chatSection = (page: Page) =>
  page.locator('div:has(> div > p:text-is("Chat Settings"))');

test.describe("Chat settings", () => {
  test("Use my earlier chats in answers is on for a new account and stays as saved", async ({
    page,
    request,
  }) => {
    const user = await createUser(request, "chat-recall");
    const recallSetting = async () =>
      (
        await (
          await request.get(`/api/v1/users/${user.id}`, {
            headers: auth(user),
          })
        ).json()
      ).response.chatRecall;

    expect(await recallSetting()).toBe(true);
    await login(page, user);
    await page.goto("/settings/preference");

    const recall = chatSection(page).getByLabel(
      "Use my earlier chats in answers"
    );
    const save = chatSection(page).getByRole("button", {
      name: "Save Changes",
    });
    await expect(recall).toBeChecked();
    await expect(save).toBeDisabled();

    await recall.uncheck();
    await expect(save).toBeEnabled();
    const saved = page.waitForResponse(
      (res) =>
        res.url().endsWith(`/api/v1/users/${user.id}`) &&
        res.request().method() === "PUT"
    );
    await save.click();
    expect((await saved).ok()).toBeTruthy();
    expect(await recallSetting()).toBe(false);

    await page.reload();
    await expect(
      chatSection(page).getByLabel("Use my earlier chats in answers")
    ).not.toBeChecked();

    await chatSection(page)
      .getByLabel("Use my earlier chats in answers")
      .check();
    await chatSection(page)
      .getByRole("button", { name: "Save Changes" })
      .click();
    await expect(page.getByText("Settings Applied!")).toBeVisible();
    expect(await recallSetting()).toBe(true);
  });
});
