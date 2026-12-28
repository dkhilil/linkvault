import { Page, expect } from "@playwright/test";
import { TestUser } from "@/e2e/data/api";

// Helpers for the chat suite (e2e/tests/chat). It needs an instance with
// CHAT_API_KEY set and CHAT_API_URL pointing at support/model-sink.mjs.

// A word only the model sink's answer has
export const ANSWER_WORD = "quokka";

// The sink titles a chat "Notes on <topic>" for a "topic..." word in it
export const newTopic = () =>
  `topic${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;

export const titleFor = (topic: string) => `Notes on ${topic}`;

export async function login(page: Page, user: TestUser) {
  await page.goto("/login");
  await page.getByTestId("username-input").fill(user.username);
  await page.getByTestId("password-input").fill("password");
  await page.getByTestId("submit-login-button").click();
  await expect(page.getByTestId("dashboard-wrapper")).toBeVisible();
}

export const chatList = (page: Page) =>
  page.getByRole("navigation", { name: "Chats" });

export const answers = (page: Page) =>
  page.getByText(/Your bookmarks mention a quokka/);

/** Sends a question and waits until its answer is complete. */
export async function ask(page: Page, question: string) {
  const before = await answers(page).count();
  const input = page.getByPlaceholder("Ask about your bookmarks…");
  await input.fill(question);
  await input.press("Enter");
  await expect(answers(page)).toHaveCount(before + 1);
  await expect(page.getByRole("button", { name: "Send" })).toBeVisible();
}

/** Opens the menu of a chat in the list and picks an item. */
export async function threadAction(page: Page, title: string, item: string) {
  const row = chatList(page)
    .getByRole("listitem")
    .filter({ has: page.getByRole("link", { name: title, exact: true }) });
  await row.hover();
  await row.getByRole("button", { name: `Options for ${title}` }).click();
  await page.getByRole("menuitem", { name: item }).click();
}

export const threadIdOf = (page: Page) =>
  Number(new URL(page.url()).pathname.match(/^\/chat\/(\d+)$/)?.[1]);
