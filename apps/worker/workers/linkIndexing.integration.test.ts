import "dotenv/config";
import { createHash } from "node:crypto";
import {
  afterAll,
  afterEach,
  beforeAll,
  describe,
  expect,
  it,
  vi,
} from "vitest";
import { prisma } from "@linkwarden/prisma";
import { Prisma } from "@linkwarden/prisma/client";
import { SEARCH_INDEX_VERSION } from "@linkwarden/lib/constants";
import { indexLinks, notIndexed } from "./linkIndexing";

const createdUserIds: number[] = [];

// `count` distinct words, none shared between different `seed`s
const uniqueWords = (seed: string, count: number) =>
  Array.from({ length: count }, (_, i) =>
    createHash("md5").update(`${seed}${i}`).digest("hex")
  ).join(" ");

const createLinks = async (
  links: Partial<Prisma.LinkUncheckedCreateInput>[]
) => {
  const suffix = `${Date.now()}_${Math.random().toString(16).slice(2)}`;
  const user = await prisma.user.create({
    data: {
      username: `link_indexing_test_${suffix}`,
      email: `link_indexing_test_${suffix}@example.com`,
    },
  });
  createdUserIds.push(user.id);

  const collection = await prisma.collection.create({
    data: { name: "Reading", ownerId: user.id, createdById: user.id },
  });

  // One at a time, so ids follow the order of `links`: the tests compare
  // them with queries ordered by id.
  const created = [];
  for (const link of links) {
    created.push(
      await prisma.link.create({
        data: {
          name: "Example",
          url: "https://example.com/page",
          collectionId: collection.id,
          createdById: user.id,
          collectionOrder: 0,
          ...link,
        },
      })
    );
  }
  return created;
};

const indexState = async (id: number, word: string) => {
  const [row] = await prisma.$queryRaw<
    {
      indexVersion: number | null;
      hasVector: boolean;
      matches: boolean | null;
      updatedAt: Date;
    }[]
  >`SELECT "indexVersion", "searchVector" IS NOT NULL AS "hasVector",
      "searchVector" @@ to_tsquery('simple', ${word}) AS matches, "updatedAt"
    FROM "Link" WHERE id = ${id}`;
  return row;
};

beforeAll(async () => {
  if (!process.env.DATABASE_URL)
    throw new Error(
      "DATABASE_URL must be set to run integration tests for linkIndexing."
    );

  await prisma.$connect();
});

afterEach(async () => {
  vi.restoreAllMocks();

  for (const id of createdUserIds.splice(0, createdUserIds.length)) {
    await prisma.user.delete({ where: { id } }).catch(() => {});
  }
});

afterAll(async () => {
  await prisma.$disconnect();
});

describe.sequential("linkIndexing integration", () => {
  it("builds the search vector and marks the link with the current index version", async () => {
    const [link] = await createLinks([
      { name: "Bookmark manager", textContent: "Self-hosted archive" },
    ]);

    await indexLinks([link.id]);

    for (const word of ["bookmark", "example", "reading", "archive"])
      expect(await indexState(link.id, word)).toMatchObject({
        indexVersion: SEARCH_INDEX_VERSION,
        matches: true,
      });
  });

  it("leaves updatedAt alone", async () => {
    const [link] = await createLinks([{ updatedAt: new Date(0) }]);

    await indexLinks([link.id]);

    expect((await indexState(link.id, "example")).updatedAt).toEqual(
      new Date(0)
    );
  });

  it("indexes the rest of a batch and a link too large with its page text, without that text", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const [small, large] = await createLinks([
      { name: "Small", textContent: "smalltext" },
      {
        name: "Large",
        // Fits on its own, but not together with the page text
        description: uniqueWords("description", 27000),
        textContent: `largetext ${uniqueWords("text", 7000)}`,
      },
    ]);

    await indexLinks([small.id, large.id]);

    expect(await indexState(small.id, "smalltext")).toMatchObject({
      indexVersion: SEARCH_INDEX_VERSION,
      matches: true,
    });
    expect(await indexState(large.id, "large")).toMatchObject({
      indexVersion: SEARCH_INDEX_VERSION,
      matches: true,
    });
    expect((await indexState(large.id, "largetext")).matches).toBe(false);
    expect(console.error).toHaveBeenCalledWith(
      expect.anything(),
      `Indexing link ${large.id} without its page text:`,
      expect.anything()
    );
  });

  it("marks a link whose vector can't be built at all as indexed without one, so it doesn't hold up later batches", async () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    const [small, huge] = await createLinks([
      { name: "Small" },
      { name: "Huge", description: uniqueWords("description", 32000) },
    ]);

    await indexLinks([huge.id, small.id]);

    expect(await indexState(huge.id, "huge")).toMatchObject({
      indexVersion: SEARCH_INDEX_VERSION,
      hasVector: false,
    });
    expect(await indexState(small.id, "small")).toMatchObject({
      indexVersion: SEARCH_INDEX_VERSION,
      matches: true,
    });
  });

  it("picks up links never indexed or indexed with an older version", async () => {
    const links = await createLinks([
      { indexVersion: null },
      { indexVersion: SEARCH_INDEX_VERSION - 1 },
      { indexVersion: SEARCH_INDEX_VERSION },
    ]);

    const pending = await prisma.$queryRaw<{ id: number }[]>`
      SELECT id FROM "Link"
      WHERE id IN (${Prisma.join(
        links.map((link) => link.id)
      )}) AND ${notIndexed}
      ORDER BY id`;

    expect(pending.map((link) => link.id)).toEqual(
      links.slice(0, 2).map((link) => link.id)
    );
  });
});
