-- Suggestions where to file links saved to Unorganized (apps/server/internal/chat).
-- Prisma's diff also dropped "LinkPassage_embedding_idx", which schema.prisma
-- can't express (see 20261213131351_chat_passages); that line is left out.

-- CreateTable
CREATE TABLE "LinkSuggestion" (
    "linkId" INTEGER NOT NULL,
    "collectionIds" INTEGER[],
    "tagIds" INTEGER[],
    "status" TEXT NOT NULL,
    "filedFromId" INTEGER,
    "addedTagIds" INTEGER[] DEFAULT ARRAY[]::INTEGER[],
    "model" TEXT NOT NULL,
    "createdAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,
    "updatedAt" TIMESTAMP(3) NOT NULL DEFAULT CURRENT_TIMESTAMP,

    CONSTRAINT "LinkSuggestion_pkey" PRIMARY KEY ("linkId")
);

-- CreateIndex
CREATE INDEX "LinkSuggestion_status_updatedAt_idx" ON "LinkSuggestion"("status", "updatedAt");

-- AddForeignKey
ALTER TABLE "LinkSuggestion" ADD CONSTRAINT "LinkSuggestion_linkId_fkey" FOREIGN KEY ("linkId") REFERENCES "Link"("id") ON DELETE CASCADE ON UPDATE CASCADE;
