-- name: ListCategories :many
SELECT * FROM categories ORDER BY name;

-- name: GetCategory :one
SELECT * FROM categories WHERE id = $1;

-- name: CreateCategory :one
INSERT INTO categories (id, name, slug) VALUES ($1, $2, $3) RETURNING *;

-- name: UpdateCategory :one
UPDATE categories SET name = $2, slug = $3 WHERE id = $1 RETURNING *;

-- name: DeleteCategory :execrows
DELETE FROM categories WHERE id = $1;

-- name: ListProducts :many
SELECT p.* FROM products p
WHERE p.deleted_at IS NULL
  AND (sqlc.narg('category')::text IS NULL
       OR p.category_id = (SELECT c.id FROM categories c WHERE c.slug = sqlc.narg('category')))
  AND (sqlc.narg('min_price')::bigint IS NULL OR p.price >= sqlc.narg('min_price'))
  AND (sqlc.narg('max_price')::bigint IS NULL OR p.price <= sqlc.narg('max_price'))
  AND (sqlc.narg('name_pattern')::text IS NULL OR p.name ILIKE sqlc.narg('name_pattern'))
ORDER BY p.id DESC
LIMIT sqlc.arg('row_limit') OFFSET sqlc.arg('row_offset');

-- name: CountProducts :one
SELECT count(*) FROM products p
WHERE p.deleted_at IS NULL
  AND (sqlc.narg('category')::text IS NULL
       OR p.category_id = (SELECT c.id FROM categories c WHERE c.slug = sqlc.narg('category')))
  AND (sqlc.narg('min_price')::bigint IS NULL OR p.price >= sqlc.narg('min_price'))
  AND (sqlc.narg('max_price')::bigint IS NULL OR p.price <= sqlc.narg('max_price'))
  AND (sqlc.narg('name_pattern')::text IS NULL OR p.name ILIKE sqlc.narg('name_pattern'));

-- name: GetProduct :one
SELECT * FROM products WHERE id = $1 AND deleted_at IS NULL;

-- name: CreateProduct :one
INSERT INTO products (id, category_id, name, description, price, stock)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: UpdateProduct :one
UPDATE products
SET category_id = $2, name = $3, description = $4, price = $5, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL
RETURNING *;

-- name: DeleteProduct :execrows
UPDATE products SET deleted_at = now(), category_id = NULL
WHERE id = $1 AND deleted_at IS NULL;

-- name: AdjustStock :one
UPDATE products SET stock = stock + sqlc.arg('delta')::integer, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL AND stock + sqlc.arg('delta')::integer >= 0
RETURNING *;

-- name: InsertReservation :execrows
INSERT INTO stock_reservations (order_id, status) VALUES ($1, $2)
ON CONFLICT (order_id) DO NOTHING;

-- name: GetReservationForUpdate :one
SELECT * FROM stock_reservations WHERE order_id = $1 FOR UPDATE;

-- name: SetReservationReleased :exec
UPDATE stock_reservations SET status = 'released' WHERE order_id = $1;

-- The row lock and the stock check happen in one atomic statement, so two
-- orders can never both take the last item.
-- name: TakeStock :one
UPDATE products SET stock = stock - sqlc.arg('quantity')::integer, updated_at = now()
WHERE id = $1 AND deleted_at IS NULL AND stock >= sqlc.arg('quantity')::integer
RETURNING name, price;

-- name: InsertReservationItem :exec
INSERT INTO stock_reservation_items (order_id, product_id, product_name, unit_price, quantity)
VALUES ($1, $2, $3, $4, $5);

-- name: ListReservationItems :many
SELECT * FROM stock_reservation_items WHERE order_id = $1 ORDER BY product_id;

-- name: ReturnStock :exec
UPDATE products SET stock = stock + sqlc.arg('quantity')::integer, updated_at = now()
WHERE id = $1;
