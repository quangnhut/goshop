-- name: InsertOrder :execrows
INSERT INTO orders (id, user_id, idempotency_key, request_hash, status)
VALUES ($1, $2, $3, $4, 'pending')
ON CONFLICT (user_id, idempotency_key) DO NOTHING;

-- name: InsertOrderItem :exec
INSERT INTO order_items (order_id, product_id, quantity) VALUES ($1, $2, $3);

-- name: GetOrderByKey :one
SELECT * FROM orders WHERE user_id = $1 AND idempotency_key = $2;

-- name: GetOrder :one
SELECT * FROM orders WHERE id = $1;

-- name: ListOrders :many
SELECT * FROM orders
WHERE (sqlc.narg('user_id')::uuid IS NULL OR user_id = sqlc.narg('user_id'))
ORDER BY id DESC
LIMIT sqlc.arg('row_limit') OFFSET sqlc.arg('row_offset');

-- name: CountOrders :one
SELECT count(*) FROM orders
WHERE (sqlc.narg('user_id')::uuid IS NULL OR user_id = sqlc.narg('user_id'));

-- name: ListOrdersAfter :many
SELECT * FROM orders WHERE id > $1 ORDER BY id LIMIT $2;

-- One query for a whole page of orders, instead of one per order (N+1).
-- name: ListItemsForOrders :many
SELECT * FROM order_items
WHERE order_id = ANY (sqlc.arg('order_ids')::uuid[])
ORDER BY order_id, product_id;

-- name: SetItemSnapshot :exec
UPDATE order_items SET name = $3, unit_price = $4
WHERE order_id = $1 AND product_id = $2;

-- name: PlaceOrder :execrows
UPDATE orders SET status = 'placed', total = $2, updated_at = now()
WHERE id = $1 AND status = 'pending';

-- name: TransitionOrder :execrows
UPDATE orders SET status = sqlc.arg('to_status'), reject_reason = sqlc.arg('reason'), updated_at = now()
WHERE id = $1 AND status = ANY (sqlc.arg('from_statuses')::text[]);

-- name: ListStaleOrders :many
SELECT * FROM orders
WHERE status IN ('pending', 'cancelling') AND updated_at < sqlc.arg('older_than')
ORDER BY updated_at
LIMIT sqlc.arg('row_limit');

-- name: InsertOutbox :exec
INSERT INTO outbox (event_type, payload, trace_context) VALUES ($1, $2, $3);

-- SKIP LOCKED lets several replicas drain the outbox without blocking.
-- name: LockOutboxBatch :many
SELECT * FROM outbox ORDER BY id LIMIT $1 FOR UPDATE SKIP LOCKED;

-- name: DeleteOutbox :exec
DELETE FROM outbox WHERE id = ANY (sqlc.arg('ids')::bigint[]);

-- name: ResendUnconfirmed :execrows
WITH stuck AS (
    UPDATE orders SET event_resent = true, updated_at = now()
    WHERE id IN (
        SELECT o.id FROM orders o
        WHERE o.status = 'placed' AND NOT o.event_resent AND o.updated_at < sqlc.arg('older_than')
        ORDER BY o.updated_at
        LIMIT sqlc.arg('row_limit')
        FOR UPDATE SKIP LOCKED
    )
    RETURNING id, user_id
)
INSERT INTO outbox (event_type, payload)
SELECT sqlc.arg('event_type'), jsonb_build_object('order_id', id, 'user_id', user_id) FROM stuck;
