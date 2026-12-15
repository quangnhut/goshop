// Package product owns the catalog and is the only writer of stock.
package product

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"google.golang.org/grpc/codes"

	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/product/db"
)

// Errors returned by Service.
var (
	ErrNotFound          = apperr.New(codes.NotFound, "PRODUCT_NOT_FOUND", "product not found")
	ErrCategoryNotFound  = apperr.New(codes.NotFound, "CATEGORY_NOT_FOUND", "category not found")
	ErrUnknownCategory   = apperr.New(codes.InvalidArgument, "UNKNOWN_CATEGORY", "category does not exist")
	ErrSlugTaken         = apperr.New(codes.AlreadyExists, "SLUG_TAKEN", "category slug is already used")
	ErrCategoryInUse     = apperr.New(codes.FailedPrecondition, "CATEGORY_IN_USE", "category still has products")
	ErrInsufficientStock = apperr.New(codes.FailedPrecondition, "INSUFFICIENT_STOCK", "not enough stock")
	ErrReleased          = apperr.New(codes.Aborted, "RESERVATION_RELEASED", "the reservation was already released")
)

// Filter selects products. Nil fields do not filter.
type Filter struct {
	Category           *string
	MinPrice, MaxPrice *int64
	Query              *string
	Limit, Offset      int32
}

// Item is a quantity of one product.
type Item struct {
	ProductID uuid.UUID
	Quantity  int32
}

// Store persists the catalog.
type Store interface {
	Categories(ctx context.Context) ([]db.Category, error)
	Category(ctx context.Context, id uuid.UUID) (db.Category, error)
	CreateCategory(ctx context.Context, p db.CreateCategoryParams) (db.Category, error)
	UpdateCategory(ctx context.Context, p db.UpdateCategoryParams) (db.Category, error)
	DeleteCategory(ctx context.Context, id uuid.UUID) error

	Products(ctx context.Context, f Filter) ([]db.Product, int64, error)
	Product(ctx context.Context, id uuid.UUID) (db.Product, error)
	CreateProduct(ctx context.Context, p db.CreateProductParams) (db.Product, error)
	UpdateProduct(ctx context.Context, p db.UpdateProductParams) (db.Product, error)
	DeleteProduct(ctx context.Context, id uuid.UUID) error
	AdjustStock(ctx context.Context, id uuid.UUID, delta int32) (db.Product, error)

	// Reserve takes stock for all items or none, once per order.
	Reserve(ctx context.Context, orderID uuid.UUID, items []Item) ([]db.StockReservationItem, error)
	// Release gives the stock back, once per order.
	Release(ctx context.Context, orderID uuid.UUID) ([]db.StockReservationItem, error)
}

// Cache holds single products. Its errors never fail a request.
type Cache interface {
	Get(ctx context.Context, id uuid.UUID) (p db.Product, found bool, err error)
	Set(ctx context.Context, p db.Product) error
	Delete(ctx context.Context, ids ...uuid.UUID) error
}

// Service implements the catalog rules on top of Store and Cache.
type Service struct {
	Store // category and list operations need no extra logic
	cache Cache
}

// NewService returns a Service.
func NewService(store Store, cache Cache) *Service { return &Service{Store: store, cache: cache} }

// Product reads through the cache.
func (s *Service) Product(ctx context.Context, id uuid.UUID) (db.Product, error) {
	p, found, err := s.cache.Get(ctx, id)
	if err != nil {
		slog.WarnContext(ctx, "cache read failed", "error", err)
	}
	if found {
		return p, nil
	}
	p, err = s.Store.Product(ctx, id)
	if err != nil {
		return db.Product{}, err
	}
	if err := s.cache.Set(ctx, p); err != nil {
		slog.WarnContext(ctx, "cache write failed", "error", err)
	}
	return p, nil
}

// UpdateProduct changes everything except stock.
func (s *Service) UpdateProduct(ctx context.Context, p db.UpdateProductParams) (db.Product, error) {
	out, err := s.Store.UpdateProduct(ctx, p)
	if err == nil {
		s.invalidate(ctx, p.ID)
	}
	return out, err
}

// DeleteProduct hides the product. Orders keep their own copy of its name and price.
func (s *Service) DeleteProduct(ctx context.Context, id uuid.UUID) error {
	err := s.Store.DeleteProduct(ctx, id)
	if err == nil {
		s.invalidate(ctx, id)
	}
	return err
}

// AdjustStock adds delta, which may be negative, to the stock.
func (s *Service) AdjustStock(ctx context.Context, id uuid.UUID, delta int32) (db.Product, error) {
	p, err := s.Store.AdjustStock(ctx, id, delta)
	if err == nil {
		s.invalidate(ctx, id)
	}
	return p, err
}

// Reserve merges duplicate lines and takes the stock.
func (s *Service) Reserve(ctx context.Context, orderID uuid.UUID, items []Item) ([]db.StockReservationItem, error) {
	if len(items) == 0 {
		return nil, apperr.Invalid("no items to reserve")
	}
	merged := make(map[uuid.UUID]int32, len(items))
	for _, it := range items {
		if it.Quantity <= 0 {
			return nil, apperr.Invalid("quantity must be positive")
		}
		merged[it.ProductID] += it.Quantity
	}
	lines := make([]Item, 0, len(merged))
	for id, qty := range merged {
		lines = append(lines, Item{id, qty})
	}
	// Locking rows in one global order prevents deadlocks between two orders that
	// contain the same products.
	slices.SortFunc(lines, func(a, b Item) int { return cmp.Compare(a.ProductID.String(), b.ProductID.String()) })

	reserved, err := s.Store.Reserve(ctx, orderID, lines)
	if err == nil {
		s.invalidate(ctx, productIDs(reserved)...)
	}
	return reserved, err
}

// Release gives an order's stock back.
func (s *Service) Release(ctx context.Context, orderID uuid.UUID) error {
	released, err := s.Store.Release(ctx, orderID)
	if err == nil && len(released) > 0 {
		s.invalidate(ctx, productIDs(released)...)
	}
	return err
}

// invalidate runs even if the client has gone away. When it fails, the cache TTL
// limits how long the old value can be served.
func (s *Service) invalidate(ctx context.Context, ids ...uuid.UUID) {
	if err := s.cache.Delete(context.WithoutCancel(ctx), ids...); err != nil {
		slog.WarnContext(ctx, "cache invalidation failed", "error", err)
	}
}

func productIDs(items []db.StockReservationItem) []uuid.UUID {
	ids := make([]uuid.UUID, len(items))
	for i, it := range items {
		ids[i] = it.ProductID
	}
	return ids
}

// likePattern turns user input into a literal substring match.
func likePattern(q *string) *string {
	if q == nil {
		return nil
	}
	p := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(*q) + "%"
	return &p
}
