-- Passages of links with their embeddings, for the chat (apps/server/internal/chat).

-- pgvector is not a trusted extension: creating it needs a superuser, which
-- the deployment's postgres user is. Its image (deploy/postgres) has it.
CREATE EXTENSION IF NOT EXISTS vector;

-- CreateTable
CREATE TABLE "LinkPassage" (
    "id" SERIAL NOT NULL,
    "linkId" INTEGER NOT NULL,
    "position" INTEGER NOT NULL,
    "content" TEXT NOT NULL,
    "embedding" vector(1024) NOT NULL,

    CONSTRAINT "LinkPassage_pkey" PRIMARY KEY ("id")
);

-- CreateTable
CREATE TABLE "LinkPassageSource" (
    "linkId" INTEGER NOT NULL,
    "hash" TEXT NOT NULL,
    "model" TEXT NOT NULL,
    "linkUpdatedAt" TIMESTAMP(3) NOT NULL,
    "indexedAt" TIMESTAMP(3) NOT NULL,

    CONSTRAINT "LinkPassageSource_pkey" PRIMARY KEY ("linkId")
);

-- CreateIndex
CREATE UNIQUE INDEX "LinkPassage_linkId_position_key" ON "LinkPassage"("linkId", "position");

-- Nearest passages by cosine distance (embedding <=> query). Not in
-- schema.prisma, which has no syntax for it.
CREATE INDEX "LinkPassage_embedding_idx" ON "LinkPassage" USING hnsw ("embedding" vector_cosine_ops);

-- AddForeignKey
ALTER TABLE "LinkPassage" ADD CONSTRAINT "LinkPassage_linkId_fkey" FOREIGN KEY ("linkId") REFERENCES "Link"("id") ON DELETE CASCADE ON UPDATE CASCADE;

-- AddForeignKey
ALTER TABLE "LinkPassageSource" ADD CONSTRAINT "LinkPassageSource_linkId_fkey" FOREIGN KEY ("linkId") REFERENCES "Link"("id") ON DELETE CASCADE ON UPDATE CASCADE;
