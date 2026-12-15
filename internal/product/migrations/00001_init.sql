-- +goose Up
CREATE EXTENSION IF NOT EXISTS pg_trgm;

CREATE TABLE categories (
    id         uuid PRIMARY KEY,
    name       text        NOT NULL,
    slug       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT categories_slug_key UNIQUE (slug)
);

CREATE TABLE products (
    id          uuid PRIMARY KEY,
    -- NULL only once the product is deleted, so its category can be too.
    category_id uuid REFERENCES categories (id),
    name        text        NOT NULL,
    description text        NOT NULL DEFAULT '',
    price       bigint      NOT NULL CHECK (price >= 0),
    stock       integer     NOT NULL CHECK (stock >= 0),
    created_at  timestamptz NOT NULL DEFAULT now(),
    updated_at  timestamptz NOT NULL DEFAULT now(),
    deleted_at  timestamptz,
    CHECK (category_id IS NOT NULL OR deleted_at IS NOT NULL)
);
CREATE INDEX products_category_idx ON products (category_id, id DESC) WHERE deleted_at IS NULL;
CREATE INDEX products_price_idx ON products (price) WHERE deleted_at IS NULL;
CREATE INDEX products_live_idx ON products (id DESC) WHERE deleted_at IS NULL;
CREATE INDEX products_name_trgm_idx ON products USING gin (name gin_trgm_ops) WHERE deleted_at IS NULL;

CREATE TABLE stock_reservations (
    order_id   uuid PRIMARY KEY,
    status     text        NOT NULL CHECK (status IN ('reserved', 'released')),
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE stock_reservation_items (
    order_id     uuid    NOT NULL REFERENCES stock_reservations (order_id) ON DELETE CASCADE,
    product_id   uuid    NOT NULL REFERENCES products (id),
    product_name text    NOT NULL,
    unit_price   bigint  NOT NULL,
    quantity     integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (order_id, product_id)
);

-- +goose Down
DROP TABLE stock_reservation_items;
DROP TABLE stock_reservations;
DROP TABLE products;
DROP TABLE categories;
