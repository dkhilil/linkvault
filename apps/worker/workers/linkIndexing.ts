import { delay } from "@linkwarden/lib/utils";
import { prisma } from "@linkwarden/prisma";
import { Prisma } from "@linkwarden/prisma/client";
import { SEARCH_INDEX_VERSION } from "@linkwarden/lib/constants";

const takeCount = Number(process.env.INDEX_TAKE_COUNT || "") || 200;

// Links without a search vector, or with one built by an older
// link_search_vector() (the web app also resets "indexVersion" to null when a
// link's searchable data changes).
export const notIndexed = Prisma.sql`"indexVersion" IS DISTINCT FROM ${SEARCH_INDEX_VERSION}`;

// Raw SQL so "updatedAt" stays as it is: indexing doesn't change the link.
const setSearchVector = (ids: number[], withText: boolean) =>
  prisma.$executeRaw`
    UPDATE "Link"
    SET "searchVector" = link_search_vector(id, ${withText}),
        "indexVersion" = ${SEARCH_INDEX_VERSION}
    WHERE id IN (${Prisma.join(ids)})`;

// The database refused the statement, as opposed to not being reachable.
const isRejected = (err: unknown) =>
  err instanceof Prisma.PrismaClientKnownRequestError && err.code === "P2010";

// One link's vector failing to build (too large for a tsvector) fails the
// whole batch, so the batch is retried link by link: a link that fails with
// its page text is indexed without it, and one that fails even then is marked
// indexed without a vector, so it doesn't come back in every batch.
export async function indexLinks(ids: number[]) {
  try {
    await setSearchVector(ids, true);
    return;
  } catch (err) {
    if (!isRejected(err)) throw err;
  }

  for (const id of ids) {
    try {
      await setSearchVector([id], true);
      continue;
    } catch (err) {
      if (!isRejected(err)) throw err;
      console.error(
        "\x1b[34m%s\x1b[0m",
        `Indexing link ${id} without its page text:`,
        err
      );
    }

    try {
      await setSearchVector([id], false);
      continue;
    } catch (err) {
      if (!isRejected(err)) throw err;
      console.error(
        "\x1b[34m%s\x1b[0m",
        `Link ${id} can't be indexed, leaving it out of search:`,
        err
      );
    }

    await prisma.$executeRaw`
      UPDATE "Link"
      SET "searchVector" = NULL, "indexVersion" = ${SEARCH_INDEX_VERSION}
      WHERE id = ${id}`;
  }
}

export async function startIndexing(interval = 10) {
  console.log("\x1b[34m%s\x1b[0m", "Starting link indexing...");

  while (true) {
    let backlog = false;

    try {
      // Newest first: those are the links someone is most likely to look for
      const links = await prisma.$queryRaw<{ id: number }[]>`
        SELECT id FROM "Link" WHERE ${notIndexed}
        ORDER BY id DESC LIMIT ${takeCount}`;

      if (links.length > 0) {
        await indexLinks(links.map((link) => link.id));

        console.log(
          "\x1b[34m%s\x1b[0m",
          `Indexed ${links.length} link${links.length === 1 ? "" : "s"}.`
        );
      }

      // A full batch means more are likely waiting, e.g. every link after an
      // upgrade to a new SEARCH_INDEX_VERSION
      backlog = links.length === takeCount;
    } catch (err) {
      console.error("\x1b[34m%s\x1b[0m", "Error indexing links:", err);
    }

    if (!backlog) await delay(interval);
  }
}
