-- Full-text search in PostgreSQL, replacing Meilisearch.
--
-- Link."searchVector" holds a link's words, written by the worker's indexing
-- with link_search_vector() whenever "indexVersion" is behind. Queries match
-- it with to_tsquery('simple', ...) over words run through
-- link_search_words(), so both sides split and fold text the same way.

-- unaccent is a trusted extension (PostgreSQL 13+), so the database owner can
-- create it without superuser rights.
CREATE EXTENSION IF NOT EXISTS unaccent;

-- Lowercases, strips accents and turns ASCII punctuation into spaces, so
-- "en.wikipedia.org/wiki/Bookmark" is the words en, wikipedia, org, wiki,
-- bookmark. The class is spelled out rather than [[:punct:]] so it doesn't
-- depend on the database's locale; letters of any script are kept.
CREATE FUNCTION link_search_words(t text) RETURNS text
LANGUAGE sql STABLE PARALLEL SAFE
AS $$ SELECT regexp_replace(lower(unaccent(coalesce(t, ''))), '[!-/:-@\[-`{-~]+', ' ', 'g') $$;

-- The search vector of one link. 'simple' doesn't stem, so no language is
-- assumed. Weights rank where a word was found: name and tags, then URL and
-- description, then collection name and page description, then page text.
-- The page text is cut to a length a tsvector can always hold (1 MB).
-- with_text = false leaves the page text out: the worker falls back to it for
-- a link whose vector fails to build with the text (e.g. too large).
CREATE FUNCTION link_search_vector(link_id integer, with_text boolean DEFAULT true) RETURNS tsvector
LANGUAGE sql STABLE PARALLEL SAFE
AS $$
  SELECT
    setweight(to_tsvector('simple', link_search_words(l.name)), 'A') ||
    setweight(to_tsvector('simple', link_search_words(
      (SELECT string_agg(t.name, ' ') FROM "_LinkToTag" lt JOIN "Tag" t ON t.id = lt."B" WHERE lt."A" = l.id))), 'A') ||
    setweight(to_tsvector('simple', link_search_words(l.url)), 'B') ||
    setweight(to_tsvector('simple', link_search_words(l.description)), 'B') ||
    setweight(to_tsvector('simple', link_search_words(c.name)), 'C') ||
    setweight(to_tsvector('simple', link_search_words(l."metaDescription")), 'C') ||
    CASE WHEN with_text THEN
      setweight(to_tsvector('simple', link_search_words(left(l."textContent", 200000))), 'D')
    ELSE ''::tsvector END
  FROM "Link" l JOIN "Collection" c ON c.id = l."collectionId"
  WHERE l.id = link_id
$$;

-- AlterTable
ALTER TABLE "Link" ADD COLUMN     "searchVector" tsvector;

-- CreateIndex
CREATE INDEX "Link_searchVector_idx" ON "Link" USING GIN ("searchVector");
