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
    -- <field> alone for a field that has any. numbers: the values of the number and time fields. Every search reads the
    -- whole table for the documents its filter lets through, so what is long stands in others.
    EXECUTE format('CREATE TABLE doc_%s (
        id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
        key text COLLATE "C" NOT NULL UNIQUE,
        digest bytea NOT NULL,
        put_at timestamptz NOT NULL DEFAULT now(),
        has_vector boolean NOT NULL DEFAULT false,
        lens int[] NOT NULL,
        tags text[] COLLATE "C" NOT NULL,
        numbers numeric[] NOT NULL,
        refs text[] COLLATE "C" NOT NULL) WITH (fillfactor = 90)', g);
    EXECUTE format('CREATE INDEX ON doc_%s USING gin (tags) WITH (fastupdate = off)', g);
    EXECUTE format('CREATE INDEX ON doc_%s USING gin (refs) WITH (fastupdate = off)', g);
    -- words: the terms of all text fields, <field><term>, and <field><term><mark> for each count the term reaches in
    -- the field (ops/lexemes.go). New ones wait in a list that flush_words empties: four times faster than one by one
    -- for 1000 documents.
    EXECUTE format('CREATE TABLE word_%s (doc bigint PRIMARY KEY, words tsvector NOT NULL)', g);
    EXECUTE format('CREATE INDEX words_%s ON word_%s USING gin (words) WITH (fastupdate = on)', g, g);
    -- source: the document as it was put, without its vector. terms: the terms of each text field in order, one
    -- space before and after each.
    EXECUTE format('CREATE TABLE body_%s (doc bigint PRIMARY KEY, source jsonb NOT NULL, terms text[] NOT NULL)', g);
    EXECUTE format('CREATE TABLE completion_%s (
        key text COLLATE "C" NOT NULL,
        doc bigint NOT NULL,
        text text COLLATE "C" NOT NULL,
        weight int NOT NULL)', g);
    EXECUTE format('CREATE INDEX ON completion_%s (key)', g);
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
    EXECUTE format('DROP TABLE IF EXISTS doc_%s, word_%s, body_%s, completion_%s, vector_%s', g, g, g, g, g);
END
$$;
-- +goose StatementEnd
