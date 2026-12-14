-- +goose Up
CREATE EXTENSION IF NOT EXISTS vector SCHEMA public;

CREATE TABLE search_index (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    name text COLLATE "C" NOT NULL UNIQUE
);

-- One build of an index: the one that serves, the one being built beside it, or one that waits to be removed. Its
-- documents are in the tables <what>_<id> that make_generation creates.
CREATE TABLE generation (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    index_id bigint NOT NULL REFERENCES search_index ON DELETE CASCADE,
    state text NOT NULL CHECK (state IN ('serving', 'building', 'retired')),
    settings jsonb NOT NULL,
    analysis int NOT NULL,
    copied_to bigint NOT NULL DEFAULT 0
);
CREATE UNIQUE INDEX generation_state ON generation (index_id, state) WHERE state <> 'retired';

-- The running Gear may only read and write rows, so the tables of a generation are made, kept and dropped by functions
-- with the rights of their owner. They take numbers and a fixed word, never a name. Nobody but the Gear's role may
-- use the schema, so nobody else can call them.

-- +goose StatementBegin
CREATE FUNCTION make_generation(g bigint, dimensions int, half boolean, distance text) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = gear_search, public, pg_temp AS $$
DECLARE
    kind text := CASE WHEN half THEN 'halfvec' ELSE 'vector' END;
    class text := CASE distance WHEN 'cosine' THEN 'cosine' WHEN 'inner_product' THEN 'ip' WHEN 'l2' THEN 'l2' END;
    graph boolean := dimensions <= CASE WHEN half THEN 4000 ELSE 2000 END;
BEGIN
    -- lens: the number of terms in each text field. tags: the values of the keyword fields, <field>:<value>, and
    -- <field> alone for a field that has any. numbers: the values of the number and time fields. words: the terms of
    -- all text fields, <field><term>, and <field><term><mark> for each count the term reaches in the field
    -- (ops/lexemes.go).
    -- A search reads the row of every document that has one of its words, and for the statistics the rows of all that its
    -- filter lets through, but never the words themselves: the index has answered that. So they alone belong out of
    -- line, which PostgreSQL does only in rows above 2 KB; wide, which then compresses to some 40 bytes, makes every row
    -- one of those. With a million documents that made the counting of a word 13 times faster (README.md).
    EXECUTE format('CREATE TABLE doc_%s (
        id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
        key text COLLATE "C" NOT NULL UNIQUE,
        has_vector boolean NOT NULL DEFAULT false,
        lens int[] NOT NULL,
        tags text[] COLLATE "C" NOT NULL,
        numbers numeric[] NOT NULL,
        words tsvector NOT NULL,
        wide text NOT NULL DEFAULT repeat('' '', 2100)) WITH (fillfactor = 90, toast_tuple_target = 1024)', g);
    EXECUTE format('ALTER TABLE doc_%s ALTER words SET STORAGE EXTERNAL, ALTER key SET STORAGE MAIN, ALTER lens SET STORAGE MAIN, ALTER tags SET STORAGE MAIN,
        ALTER numbers SET STORAGE MAIN, ALTER wide SET STORAGE MAIN, ALTER words SET STATISTICS 0, ALTER wide SET STATISTICS 0', g);
    EXECUTE format('CREATE INDEX ON doc_%s USING gin (tags) WITH (fastupdate = off)', g);
    -- New words wait in a list that flush_words empties: four times faster than one by one for 1000 documents.
    EXECUTE format('CREATE INDEX words_%s ON doc_%s USING gin (words) WITH (fastupdate = on)', g, g);
    -- source: the document as it was put, without its vector, and digest its SHA-256. terms: the terms of each text
    -- field in order, one space before and after each. Who changes a row here has locked that of doc.
    EXECUTE format('CREATE TABLE body_%s (
        doc bigint PRIMARY KEY,
        digest bytea NOT NULL,
        put_at timestamptz NOT NULL DEFAULT now(),
        refs text[] COLLATE "C" NOT NULL,
        source jsonb NOT NULL,
        terms text[] NOT NULL)', g);
    EXECUTE format('CREATE INDEX ON body_%s USING gin (refs) WITH (fastupdate = off)', g);
    EXECUTE format('CREATE TABLE completion_%s (
        key text COLLATE "C" NOT NULL,
        doc bigint NOT NULL,
        text text COLLATE "C" NOT NULL,
        weight int NOT NULL)', g);
    EXECUTE format('CREATE INDEX ON completion_%s (key)', g);
    -- What begins with one letter or two is a good part of all there is, so there it is read in the order of the answer;
    -- the first character of a key is its kind (ops/complete.go).
    EXECUTE format('CREATE INDEX ON completion_%s (left(key, 2), weight DESC, text)', g);
    EXECUTE format('CREATE INDEX ON completion_%s (left(key, 3), weight DESC, text)', g);
    EXECUTE format('CREATE INDEX ON completion_%s (doc)', g);
    IF dimensions > 0 THEN
        EXECUTE format('CREATE TABLE vector_%s (doc bigint PRIMARY KEY, embedding %s(%s) NOT NULL) WITH (toast_tuple_target = 8160)', g, kind, dimensions);
        IF graph THEN
            EXECUTE format('CREATE INDEX ON vector_%s USING hnsw (embedding %s_%s_ops)', g, kind, class);
        END IF;
    END IF;
END
$$;
-- +goose StatementEnd

-- Every search reads the list of new words from end to end for each word it looks up, so a writer empties it before it
-- commits.

-- +goose StatementBegin
CREATE FUNCTION flush_words(g bigint) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = gear_search, public, pg_temp AS $$
BEGIN
    PERFORM gin_clean_pending_list(format('words_%s', g)::regclass);
END
$$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION drop_generation(g bigint) RETURNS void
LANGUAGE plpgsql SECURITY DEFINER SET search_path = gear_search, public, pg_temp AS $$
BEGIN
    EXECUTE format('DROP TABLE IF EXISTS doc_%s, body_%s, completion_%s, vector_%s', g, g, g, g);
END
$$;
-- +goose StatementEnd
