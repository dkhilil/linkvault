import { prisma } from "@linkwarden/prisma";
import { User } from "@linkwarden/prisma/client";

export default async function getUsers(user: User) {
  if (user.id !== Number(process.env.NEXT_PUBLIC_ADMIN || 1))
    return { response: "Permission denied.", status: 401 };

  const users = await prisma.user.findMany({
    select: {
      id: true,
      username: true,
      email: true,
      emailVerified: true,
      createdAt: true,
    },
  });

  return {
    response: users.sort((a, b) => a.id - b.id),
    status: 200,
  };
}
