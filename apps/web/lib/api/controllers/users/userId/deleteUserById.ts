import { prisma } from "@linkwarden/prisma";
import checkPassword from "@/lib/api/checkPassword";
import { removeFolder, removeFile } from "@linkwarden/filesystem";
import { DeleteUserBody } from "@linkwarden/types/global";
import { meiliClient } from "@linkwarden/lib/meilisearchClient";

export default async function deleteUserById(
  userId: number,
  body: DeleteUserBody,
  isServerAdmin: boolean,
  queryId: number
) {
  const user = await prisma.user.findUnique({
    where: { id: userId },
  });

  if (!user) {
    return {
      response: "Invalid credentials.",
      status: 404,
    };
  }

  if (!isServerAdmin) {
    if (queryId !== userId)
      return {
        response: "Permission denied.",
        status: 401,
      };

    if (!user.password)
      return {
        response:
          "User has no password. Please set one by resetting your password.",
        status: 401,
      };

    const passwordCheck = await checkPassword(
      user.id,
      user.password,
      body.password
    );

    if (passwordCheck.status === "too_many_attempts")
      return {
        response: passwordCheck.response,
        status: 429,
      };

    if (passwordCheck.status === "incorrect") {
      return {
        response: "Invalid credentials.",
        status: 401,
      };
    }
  }

  // Delete the user and all related data within a transaction
  await prisma
    .$transaction(
      async (prisma) => {
        const links = await prisma.link.findMany({
          where: { collection: { ownerId: queryId } },
          select: { id: true },
        });

        const linkIds = links.map((link) => link.id);

        await meiliClient?.index("links").deleteDocuments(linkIds);

        const collections = await prisma.collection.findMany({
          where: { ownerId: queryId },
        });

        await Promise.all(
          collections.map(async (collection) => {
            await removeFolder({ filePath: `archives/${collection.id}` });
            await removeFolder({
              filePath: `archives/preview/${collection.id}`,
            });
          })
        );

        await removeFile({ filePath: `uploads/avatar/${queryId}.jpg` });

        // Finally, delete the user
        await prisma.user.delete({
          where: { id: queryId },
        });
      },
      { timeout: 20000 }
    )
    .catch((err) => console.log(err));

  return {
    response: "User account and all related data deleted successfully.",
    status: 200,
  };
}
