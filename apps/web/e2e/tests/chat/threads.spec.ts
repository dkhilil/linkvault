import { expect, test } from "../../index";
import { APIRequestContext } from "@playwright/test";
import { auth, createUser, TestUser } from "@/e2e/data/api";
import {
  ANSWER_WORD,
  answers,
  ask,
  chatList,
  login,
  newTopic,
  threadAction,
  threadIdOf,
  titleFor,
} from "@/e2e/support/chat";

async function createNamedCollection(
  request: APIRequestContext,
  user: TestUser,
  name: string,
  parentId?: number
) {
  const created = await request.post("/api/v1/collections", {
    headers: auth(user),
    data: { name, parentId },
  });
  expect(created.ok()).toBeTruthy();
  return (await created.json()).response.id as number;
}

test.describe("Saved chats", () => {
  test("a first question makes a chat with its own URL and generated title, kept across reloads and follow-ups", async ({
    page,
    request,
  }) => {
    const user = await createUser(request, "chat-thread");
    await login(page, user);
    await page.goto("/chat");

    const topic = newTopic();
    const question = `What did I save about ${topic}?`;
    await ask(page, question);

    await expect(page).toHaveURL(/\/chat\/\d+$/);
    const id = threadIdOf(page);
    const title = chatList(page).getByRole("link", { name: titleFor(topic) });
    await expect(title).toBeVisible();
    await expect(title).toHaveAttribute("aria-current", "page");
    await expect(
      chatList(page)
        .getByRole("region", { name: "Today" })
        .getByRole("link", { name: titleFor(topic) })
    ).toBeVisible();

    await page.reload();
    await expect(page.getByText(question)).toBeVisible();
    await expect(answers(page)).toHaveCount(1);
    await expect(
      chatList(page).getByRole("link", { name: titleFor(topic) })
    ).toHaveAttribute("aria-current", "page");

    const followUp = `And what else about ${topic}?`;
    await ask(page, followUp);
    expect(threadIdOf(page)).toBe(id);
    await expect(answers(page)).toHaveCount(2);

    await page.reload();
    await expect(page.getByText(question)).toBeVisible();
    await expect(page.getByText(followUp)).toBeVisible();
    await expect(answers(page)).toHaveCount(2);

    const res = await request.get(`/api/v1/chat/threads/${id}`, {
      headers: auth(user),
    });
    const { response } = await res.json();
    expect(response.thread.title).toBe(titleFor(topic));
    expect(response.messages.map((m: { role: string }) => m.role)).toEqual([
      "user",
      "assistant",
      "user",
      "assistant",
    ]);
    // Still one chat: the follow-up didn't start another
    const list = await request.get("/api/v1/chat/threads", {
      headers: auth(user),
    });
    expect((await list.json()).response).toHaveLength(1);
  });

  test("chats can be renamed, pinned, searched and deleted", async ({
    page,
    request,
  }) => {
    const user = await createUser(request, "chat-list");
    await login(page, user);
    await page.goto("/chat");

    const first = newTopic();
    await ask(page, `What did I save about ${first}?`);
    await expect(
      chatList(page).getByRole("link", { name: titleFor(first) })
    ).toBeVisible();
    const firstId = threadIdOf(page);

    await page.getByRole("button", { name: "New chat" }).click();
    await expect(page).toHaveURL(/\/chat$/);
    await expect(answers(page)).toHaveCount(0);

    const second = newTopic();
    await ask(page, `Anything about ${second}?`);
    await expect(
      chatList(page).getByRole("link", { name: titleFor(second) })
    ).toBeVisible();
    const secondId = threadIdOf(page);
    expect(secondId).not.toBe(firstId);

    // Rename
    const renamed = "Renamed chat";
    await threadAction(page, titleFor(first), "Rename");
    const titleInput = chatList(page).getByLabel("Chat title");
    await expect(titleInput).toHaveValue(titleFor(first));
    await titleInput.fill(renamed);
    await titleInput.press("Enter");
    await expect(
      chatList(page).getByRole("link", { name: renamed, exact: true })
    ).toBeVisible();
    await expect(
      chatList(page).getByRole("link", { name: titleFor(first) })
    ).toHaveCount(0);
    const stored = await request.get(`/api/v1/chat/threads/${firstId}`, {
      headers: auth(user),
    });
    expect((await stored.json()).response.thread.title).toBe(renamed);

    // Pin
    await threadAction(page, renamed, "Pin");
    const pinned = chatList(page).getByRole("region", { name: "Pinned" });
    await expect(
      pinned.getByRole("link", { name: renamed, exact: true })
    ).toBeVisible();
    await expect(
      chatList(page)
        .getByRole("region", { name: "Today" })
        .getByRole("link", { name: renamed, exact: true })
    ).toHaveCount(0);
    await page.reload();
    await expect(
      chatList(page)
        .getByRole("region", { name: "Pinned" })
        .getByRole("link", { name: renamed, exact: true })
    ).toBeVisible();

    // Search: the renamed chat by a word of its question, both by a word of
    // the answer
    const search = page.getByRole("searchbox", { name: "Search chats" });
    await search.fill(first);
    await expect(
      chatList(page).getByRole("link", { name: renamed, exact: true })
    ).toBeVisible();
    await expect(
      chatList(page).getByRole("link", { name: titleFor(second) })
    ).toHaveCount(0);
    await search.fill(ANSWER_WORD);
    await expect(
      chatList(page).getByRole("link", { name: titleFor(second) })
    ).toBeVisible();
    await expect(
      chatList(page).getByRole("link", { name: renamed, exact: true })
    ).toBeVisible();
    await search.fill("nothing-like-this");
    await expect(page.getByText("No chats match your search.")).toBeVisible();
    await search.fill("");

    // Delete another chat: the open one stays open
    await threadAction(page, renamed, "Delete");
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect(
      chatList(page).getByRole("link", { name: renamed, exact: true })
    ).toHaveCount(0);
    expect(threadIdOf(page)).toBe(secondId);
    const gone = await request.get(`/api/v1/chat/threads/${firstId}`, {
      headers: auth(user),
    });
    expect(gone.status()).toBe(404);

    // Delete the open chat: back to a new one
    await threadAction(page, titleFor(second), "Delete");
    await page.getByRole("button", { name: "Confirm" }).click();
    await expect(page).toHaveURL(/\/chat$/);
    await expect(page.getByText("No chats yet.")).toBeVisible();
    await expect(answers(page)).toHaveCount(0);
  });

  test("the collection filter is searched as a tree, and All collections clears it", async ({
    page,
    request,
  }) => {
    const user = await createUser(request, "chat-scope");
    const word = newTopic();
    const parentName = `Parent ${word}`;
    const childName = `Nested ${word}x`;
    const parentId = await createNamedCollection(request, user, parentName);
    const childId = await createNamedCollection(
      request,
      user,
      childName,
      parentId
    );
    const otherName = `Unrelated ${newTopic()}`;
    await createNamedCollection(request, user, otherName);

    await login(page, user);
    await page.goto("/chat");

    const picker = page.getByRole("combobox", { name: "Search in" });
    await picker.click();
    const menu = page.locator(".react-select__menu");
    await expect(menu.getByText(otherName)).toBeVisible();

    await picker.fill(`${word}x`);
    // The match shows under its parent, the other collections are gone
    await expect(menu.getByText("All collections")).toBeVisible();
    await expect(menu.getByText(parentName)).toBeVisible();
    await expect(menu.getByText(childName)).toBeVisible();
    await expect(menu.getByText(otherName)).toHaveCount(0);
    await menu.getByText(childName).click();

    const sent = page.waitForRequest(
      (req) => req.method() === "POST" && req.url().endsWith("/api/v1/chat")
    );
    await ask(page, `What did I save about ${word}?`);
    expect((await sent).postDataJSON().collectionId).toBe(childId);
    await expect(page).toHaveURL(/\/chat\/\d+$/);
    const id = threadIdOf(page);

    await picker.click();
    const patched = page.waitForResponse(
      (res) =>
        res.request().method() === "PATCH" &&
        res.url().endsWith(`/api/v1/chat/threads/${id}`)
    );
    await menu.getByText("All collections").click();
    expect((await patched).request().postDataJSON().collectionId).toBeNull();

    const res = await request.get(`/api/v1/chat/threads/${id}`, {
      headers: auth(user),
    });
    expect((await res.json()).response.thread.collectionId).toBeNull();
    await expect(
      page.locator(".react-select__single-value", {
        hasText: "All collections",
      })
    ).toBeVisible();
  });
});
