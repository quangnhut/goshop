-- +goose Up
CREATE TABLE orders (
    id              uuid PRIMARY KEY,
    user_id         uuid        NOT NULL,
    idempotency_key text        NOT NULL,
    -- Detects a key reused for a different request.
    request_hash    bytea       NOT NULL,
    status          text        NOT NULL CHECK (status IN
                        ('pending', 'placed', 'confirmed', 'rejected', 'cancelling', 'cancelled')),
    reject_reason   text        NOT NULL DEFAULT '',
    total           bigint      NOT NULL DEFAULT 0 CHECK (total >= 0),
    created_at      timestamptz NOT NULL DEFAULT now(),
    updated_at      timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT orders_idempotency_key UNIQUE (user_id, idempotency_key)
);
CREATE INDEX orders_user_idx ON orders (user_id, id DESC);
-- The reconciler only ever looks at unfinished orders.
CREATE INDEX orders_unfinished_idx ON orders (updated_at) WHERE status IN ('pending', 'cancelling');

CREATE TABLE order_items (
    order_id   uuid    NOT NULL REFERENCES orders (id) ON DELETE CASCADE,
    product_id uuid    NOT NULL,
    name       text    NOT NULL DEFAULT '',
    unit_price bigint  NOT NULL DEFAULT 0,
    quantity   integer NOT NULL CHECK (quantity > 0),
    PRIMARY KEY (order_id, product_id)
);

-- Transactional outbox: events are committed together with the order.
CREATE TABLE outbox (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    event_type    text        NOT NULL,
    payload       jsonb       NOT NULL,
    trace_context jsonb       NOT NULL DEFAULT '{}',
    created_at    timestamptz NOT NULL DEFAULT now()
);

-- +goose Down
DROP TABLE outbox;
DROP TABLE order_items;
DROP TABLE orders;
