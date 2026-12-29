-- Server-wide settings the administrator changes in the web UI: the chat's
-- models (apps/server/internal/chat).
-- Prisma's diff also dropped "LinkPassage_embedding_idx", which schema.prisma
-- can't express (see 20261213131351_chat_passages); that line is left out.

-- CreateTable
CREATE TABLE "InstanceSetting" (
    "key" TEXT NOT NULL,
    "value" TEXT NOT NULL,
    "updatedAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "InstanceSetting_pkey" PRIMARY KEY ("key")
);
