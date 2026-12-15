package product

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"io/fs"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/quangnhut/goshop/internal/platform/postgres"
	"github.com/quangnhut/goshop/internal/product/db"
)

const (
	reserved = "reserved"
	released = "released"
)

//go:embed migrations/*.sql
var migrations embed.FS

// Migrations returns the schema of this service.
func Migrations() fs.FS {
	sub, _ := fs.Sub(migrations, "migrations") // cannot fail: the path is embedded above
	return sub
}

// Repository is the PostgreSQL Store.
type Repository struct {
	pool *pgxpool.Pool
	q    *db.Queries
}

// NewRepository returns a Repository.
func NewRepository(pool *pgxpool.Pool) *Repository { return &Repository{pool: pool, q: db.New(pool)} }

// Categories implements Store.
func (r *Repository) Categories(ctx context.Context) ([]db.Category, error) {
	return r.q.ListCategories(ctx)
}

// Category implements Store.
func (r *Repository) Category(ctx context.Context, id uuid.UUID) (db.Category, error) {
	c, err := r.q.GetCategory(ctx, id)
	return c, translate(err, ErrCategoryNotFound)
}

// CreateCategory implements Store.
func (r *Repository) CreateCategory(ctx context.Context, p db.CreateCategoryParams) (db.Category, error) {
	c, err := r.q.CreateCategory(ctx, p)
	return c, translate(err, nil)
}

// UpdateCategory implements Store.
func (r *Repository) UpdateCategory(ctx context.Context, p db.UpdateCategoryParams) (db.Category, error) {
	c, err := r.q.UpdateCategory(ctx, p)
	return c, translate(err, ErrCategoryNotFound)
}

// DeleteCategory implements Store.
func (r *Repository) DeleteCategory(ctx context.Context, id uuid.UUID) error {
	n, err := r.q.DeleteCategory(ctx, id)
	switch {
	case postgres.IsForeignKeyViolation(err):
		return ErrCategoryInUse
	case err == nil && n == 0:
		return ErrCategoryNotFound
	}
	return err
}

// Products implements Store.
func (r *Repository) Products(ctx context.Context, f Filter) ([]db.Product, int64, error) {
	pattern := likePattern(f.Query)
	total, err := r.q.CountProducts(ctx, db.CountProductsParams{
		Category: f.Category, MinPrice: f.MinPrice, MaxPrice: f.MaxPrice, NamePattern: pattern,
	})
	if err != nil || total == 0 {
		return nil, 0, err
	}
	list, err := r.q.ListProducts(ctx, db.ListProductsParams{
		Category: f.Category, MinPrice: f.MinPrice, MaxPrice: f.MaxPrice, NamePattern: pattern,
		RowLimit: f.Limit, RowOffset: f.Offset,
	})
	return list, total, err
}

// Product implements Store.
func (r *Repository) Product(ctx context.Context, id uuid.UUID) (db.Product, error) {
	p, err := r.q.GetProduct(ctx, id)
	return p, translate(err, ErrNotFound)
}

// CreateProduct implements Store.
func (r *Repository) CreateProduct(ctx context.Context, p db.CreateProductParams) (db.Product, error) {
	out, err := r.q.CreateProduct(ctx, p)
	return out, translate(err, nil)
}

// UpdateProduct implements Store.
func (r *Repository) UpdateProduct(ctx context.Context, p db.UpdateProductParams) (db.Product, error) {
	out, err := r.q.UpdateProduct(ctx, p)
	return out, translate(err, ErrNotFound)
}

// DeleteProduct implements Store.
func (r *Repository) DeleteProduct(ctx context.Context, id uuid.UUID) error {
	n, err := r.q.DeleteProduct(ctx, id)
	if err == nil && n == 0 {
		return ErrNotFound
	}
	return err
}

// AdjustStock implements Store.
func (r *Repository) AdjustStock(ctx context.Context, id uuid.UUID, delta int32) (db.Product, error) {
	p, err := r.q.AdjustStock(ctx, db.AdjustStockParams{ID: id, Delta: delta})
	if errors.Is(err, pgx.ErrNoRows) {
		// No row matched: either the product is missing or stock would go negative.
		if _, err := r.Product(ctx, id); err != nil {
			return db.Product{}, err
		}
		return db.Product{}, ErrInsufficientStock
	}
	return p, err
}

// Reserve implements Store. Items must be sorted by product ID.
func (r *Repository) Reserve(ctx context.Context, orderID uuid.UUID, items []Item) ([]db.StockReservationItem, error) {
	var out []db.StockReservationItem
	err := postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		// The primary key makes a concurrent duplicate wait here for the first one.
		n, err := q.InsertReservation(ctx, db.InsertReservationParams{OrderID: orderID, Status: reserved})
		if err != nil {
			return err
		}
		if n == 0 { // a retry: return what was reserved the first time
			res, err := q.GetReservationForUpdate(ctx, orderID)
			if err != nil {
				return err
			}
			if res.Status == released {
				return ErrReleased
			}
			out, err = q.ListReservationItems(ctx, orderID)
			return err
		}
		for _, it := range items {
			row, err := q.TakeStock(ctx, db.TakeStockParams{ID: it.ProductID, Quantity: it.Quantity})
			if errors.Is(err, pgx.ErrNoRows) {
				p, err := q.GetProduct(ctx, it.ProductID)
				if err != nil {
					return translate(err, ErrNotFound.WithMessage(fmt.Sprintf("product %s not found", it.ProductID)))
				}
				return ErrInsufficientStock.WithMessage(fmt.Sprintf("not enough stock for %q", p.Name))
			}
			if err != nil {
				return err
			}
			line := db.StockReservationItem{
				OrderID: orderID, ProductID: it.ProductID, ProductName: row.Name, UnitPrice: row.Price, Quantity: it.Quantity,
			}
			if err := q.InsertReservationItem(ctx, db.InsertReservationItemParams(line)); err != nil {
				return err
			}
			out = append(out, line)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Release implements Store.
func (r *Repository) Release(ctx context.Context, orderID uuid.UUID) ([]db.StockReservationItem, error) {
	var out []db.StockReservationItem
	err := postgres.InTx(ctx, r.pool, func(tx pgx.Tx) error {
		q := r.q.WithTx(tx)
		// With nothing reserved yet, leave a marker so that a delayed Reserve fails.
		n, err := q.InsertReservation(ctx, db.InsertReservationParams{OrderID: orderID, Status: released})
		if err != nil || n == 1 {
			return err
		}
		res, err := q.GetReservationForUpdate(ctx, orderID)
		if err != nil || res.Status == released {
			return err
		}
		if out, err = q.ListReservationItems(ctx, orderID); err != nil {
			return err
		}
		for _, it := range out {
			if err := q.ReturnStock(ctx, db.ReturnStockParams{ID: it.ProductID, Quantity: it.Quantity}); err != nil {
				return err
			}
		}
		return q.SetReservationReleased(ctx, orderID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func translate(err, missing error) error {
	switch {
	case errors.Is(err, pgx.ErrNoRows) && missing != nil:
		return missing
	case postgres.IsUniqueViolation(err):
		return ErrSlugTaken
	case postgres.IsForeignKeyViolation(err):
		return ErrUnknownCategory
	}
	return err
}
