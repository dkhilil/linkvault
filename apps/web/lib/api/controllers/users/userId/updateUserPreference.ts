import { prisma } from "@linkwarden/prisma";
import {
  UpdateUserPreferenceSchemaType,
  UpdateUserPreferenceSchema,
} from "@linkwarden/lib/schemaValidation";

export default async function updateUserPreference(
  userId: number,
  body: UpdateUserPreferenceSchemaType
) {
  const dataValidation = UpdateUserPreferenceSchema.safeParse(body);

  if (!dataValidation.success) {
    return {
      response: `Error: ${
        dataValidation.error.issues[0].message
      } [${dataValidation.error.issues[0].path.join(", ")}]`,
      status: 400,
    };
  }

  const data = dataValidation.data;

  const updatedUser = await prisma.user.update({
    where: {
      id: userId,
    },
    data: {
      theme: data.theme,
      readableFontFamily: data.readableFontFamily,
      readableFontSize: data.readableFontSize,
      readableLineHeight: data.readableLineHeight,
      readableLineWidth: data.readableLineWidth,
      shareUsageAnalytics: data.shareUsageAnalytics,
    },
    include: {
      dashboardSections: true,
    },
  });

  if (!updatedUser) return { response: "User not found.", status: 404 };

  const { password, ...lessSensitiveInfo } = updatedUser;

  return { response: lessSensitiveInfo, status: 200 };
}
