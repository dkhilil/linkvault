import { prisma } from "@linkwarden/prisma";
import { GetUserByIdResponse } from "@linkwarden/types/global";

export default async function getUserById(userId: number) {
  const user = await prisma.user.findUnique({
    where: {
      id: userId,
    },
    include: {
      dashboardSections: true,
    },
  });

  if (!user) return { response: "User not found.", status: 404 };

  const { password, ...lessSensitiveInfo } = user;

  const data: GetUserByIdResponse = {
    ...lessSensitiveInfo,
    hasPassword: !!password,
  };

  return { response: data, status: 200 };
}
