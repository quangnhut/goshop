-- +goose Up
-- Set when the reconciler has published an order's event a second time.
ALTER TABLE orders ADD COLUMN event_resent boolean NOT NULL DEFAULT false;
CREATE INDEX orders_unconfirmed_idx ON orders (updated_at) WHERE status = 'placed' AND NOT event_resent;

-- +goose Down
DROP INDEX orders_unconfirmed_idx;
ALTER TABLE orders DROP COLUMN event_resent;
