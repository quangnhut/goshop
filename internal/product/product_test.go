package product_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/quangnhut/goshop/internal/product"
	"github.com/quangnhut/goshop/internal/product/db"
	"github.com/quangnhut/goshop/internal/testutil"
)

type fixture struct {
	*product.Service
	t        testing.TB
	repo     *product.Repository
	category uuid.UUID
}

func setup(t testing.TB) fixture {
	repo := product.NewRepository(testutil.Postgres(t, product.Migrations()))
	svc := product.NewService(repo, product.NewRedisCache(testutil.Redis(t, 1), time.Minute))
	c, err := svc.CreateCategory(context.Background(), db.CreateCategoryParams{ID: uuid.New(), Name: "Keyboards", Slug: "keyboards"})
	if err != nil {
		t.Fatal(err)
	}
	return fixture{svc, t, repo, c.ID}
}

func (f fixture) add(name string, price int64, stock int32) db.Product {
	f.t.Helper()
	p, err := f.CreateProduct(context.Background(), db.CreateProductParams{
		ID: uuid.Must(uuid.NewV7()), CategoryID: &f.category, Name: name, Price: price, Stock: stock,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

func (f fixture) stock(id uuid.UUID) int32 {
	f.t.Helper()
	p, err := f.repo.Product(context.Background(), id)
	if err != nil {
		f.t.Fatal(err)
	}
	return p.Stock
}

func TestConcurrentOrdersNeverOversell(t *testing.T) {
	f := setup(t)
	p := f.add("Last ones", 100, 5)
	var sold, refused atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			_, err := f.Reserve(context.Background(), uuid.New(), []product.Item{{ProductID: p.ID, Quantity: 1}})
			switch {
			case err == nil:
				sold.Add(1)
			case errors.Is(err, product.ErrInsufficientStock):
				refused.Add(1)
			default:
				t.Errorf("unexpected error: %v", err)
			}
		})
	}
	wg.Wait()
	if sold.Load() != 5 || refused.Load() != 45 || f.stock(p.ID) != 0 {
		t.Errorf("sold %d, refused %d, stock %d", sold.Load(), refused.Load(), f.stock(p.ID))
	}
}

func TestOppositeLineOrderDoesNotDeadlock(t *testing.T) {
	f := setup(t)
	a, b := f.add("A", 1, 1000), f.add("B", 1, 1000)
	var wg sync.WaitGroup
	for i := range 40 {
		items := []product.Item{{ProductID: a.ID, Quantity: 1}, {ProductID: b.ID, Quantity: 1}}
		if i%2 == 0 {
			items[0], items[1] = items[1], items[0]
		}
		wg.Go(func() {
			if _, err := f.Reserve(context.Background(), uuid.New(), items); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if f.stock(a.ID) != 960 || f.stock(b.ID) != 960 {
		t.Errorf("stock = %d, %d", f.stock(a.ID), f.stock(b.ID))
	}
}

func TestReserveIsAllOrNothing(t *testing.T) {
	f := setup(t)
	plenty, scarce := f.add("Plenty", 1, 10), f.add("Scarce", 1, 1)
	_, err := f.Reserve(context.Background(), uuid.New(), []product.Item{{plenty.ID, 1}, {scarce.ID, 2}})
	if !errors.Is(err, product.ErrInsufficientStock) {
		t.Fatalf("err = %v", err)
	}
	if f.stock(plenty.ID) != 10 || f.stock(scarce.ID) != 1 {
		t.Error("a failed reservation changed stock")
	}
	if _, err := f.Reserve(context.Background(), uuid.New(), []product.Item{{plenty.ID, 1}, {uuid.New(), 1}}); !errors.Is(err, product.ErrNotFound) {
		t.Errorf("unknown product: %v", err)
	}
}

func TestReserveAndReleaseAreIdempotent(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p := f.add("P", 250, 10)
	orderID := uuid.New()
	for range 3 {
		// Duplicate lines are merged.
		lines, err := f.Reserve(ctx, orderID, []product.Item{{p.ID, 2}, {p.ID, 1}})
		if err != nil || len(lines) != 1 || lines[0].Quantity != 3 || lines[0].UnitPrice != 250 {
			t.Fatalf("Reserve = %+v, %v", lines, err)
		}
	}
	if got := f.stock(p.ID); got != 7 {
		t.Errorf("stock after repeated reserve = %d, want 7", got)
	}
	for range 3 {
		if err := f.Release(ctx, orderID); err != nil {
			t.Fatal(err)
		}
	}
	if got := f.stock(p.ID); got != 10 {
		t.Errorf("stock after repeated release = %d, want 10", got)
	}

	// Release overtakes Reserve: the late reservation must not take stock.
	late := uuid.New()
	if err := f.Release(ctx, late); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Reserve(ctx, late, []product.Item{{p.ID, 1}}); !errors.Is(err, product.ErrReleased) {
		t.Errorf("late reserve: %v", err)
	}
}

func TestCacheIsInvalidated(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	p := f.add("Old name", 100, 10)
	read := func() db.Product {
		t.Helper()
		got, err := f.Product(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	read() // fills the cache
	if _, err := f.UpdateProduct(ctx, db.UpdateProductParams{ID: p.ID, CategoryID: &f.category, Name: "New name", Price: 200}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Name != "New name" || got.Stock != 10 {
		t.Errorf("after update: %+v", got)
	}
	if _, err := f.Reserve(ctx, uuid.New(), []product.Item{{p.ID, 4}}); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Stock != 6 {
		t.Errorf("after reserve: stock %d, want 6", got.Stock)
	}
	// Change the row behind the service's back, to prove that reads hit the cache.
	if _, err := f.repo.AdjustStock(ctx, p.ID, 1); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Stock != 6 {
		t.Errorf("expected a cached read, got stock %d", got.Stock)
	}
	if err := f.DeleteProduct(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Product(ctx, p.ID); !errors.Is(err, product.ErrNotFound) {
		t.Errorf("after delete: %v", err)
	}
}

type brokenCache struct{}

var errCache = errors.New("redis is down")

func (brokenCache) Get(context.Context, uuid.UUID) (db.Product, bool, error) {
	return db.Product{}, false, errCache
}
func (brokenCache) Set(context.Context, db.Product) error      { return errCache }
func (brokenCache) Delete(context.Context, ...uuid.UUID) error { return errCache }

func TestServiceWorksWithoutCache(t *testing.T) {
	f := setup(t)
	p := f.add("P", 1, 5)
	svc := product.NewService(f.repo, brokenCache{})
	if _, err := svc.Product(context.Background(), p.ID); err != nil {
		t.Error(err)
	}
	if _, err := svc.AdjustStock(context.Background(), p.ID, -2); err != nil {
		t.Error(err)
	}
}

func TestCacheOutageIsCheap(t *testing.T) {
	// 192.0.2.1 is reserved for documentation: connecting to it hangs.
	rdb := redis.NewClient(&redis.Options{Addr: "192.0.2.1:6379", ContextTimeoutEnabled: true})
	defer func() { _ = rdb.Close() }()
	cache := product.NewRedisCache(rdb, time.Minute)
	if _, _, err := cache.Get(context.Background(), uuid.New()); err == nil {
		t.Fatal("expected the first read to fail")
	}
	start := time.Now()
	for range 100 {
		if _, found, err := cache.Get(context.Background(), uuid.New()); found || err != nil {
			t.Fatalf("read while cooling down = %v, %v", found, err)
		}
	}
	if took := time.Since(start); took > 100*time.Millisecond {
		t.Errorf("100 reads took %v", took)
	}
}

func TestFilters(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.add("Cheap 100% cotton", 100, 1)
	f.add("Middle", 200, 1)
	f.add("Expensive", 300, 1)
	ptr := func(s string) *string { return &s }
	num := func(n int64) *int64 { return &n }
	tests := map[string]struct {
		filter product.Filter
		total  int64
		rows   int
	}{
		"all":              {product.Filter{Limit: 10}, 3, 3},
		"page":             {product.Filter{Limit: 2, Offset: 2}, 3, 1},
		"category":         {product.Filter{Category: ptr("keyboards"), Limit: 10}, 3, 3},
		"unknown category": {product.Filter{Category: ptr("nope"), Limit: 10}, 0, 0},
		"price range":      {product.Filter{MinPrice: num(150), MaxPrice: num(250), Limit: 10}, 1, 1},
		"name":             {product.Filter{Query: ptr("MIDD"), Limit: 10}, 1, 1},
		"literal percent":  {product.Filter{Query: ptr("%"), Limit: 10}, 1, 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			rows, total, err := f.Products(ctx, tt.filter)
			if err != nil || total != tt.total || len(rows) != tt.rows {
				t.Errorf("got %d rows, total %d, err %v", len(rows), total, err)
			}
		})
	}
}

func TestCategoryRules(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.CreateCategory(ctx, db.CreateCategoryParams{ID: uuid.New(), Name: "X", Slug: "keyboards"}); !errors.Is(err, product.ErrSlugTaken) {
		t.Errorf("duplicate slug: %v", err)
	}
	p := f.add("P", 1, 1)
	if err := f.DeleteCategory(ctx, f.category); !errors.Is(err, product.ErrCategoryInUse) {
		t.Errorf("category in use: %v", err)
	}
	if err := f.DeleteProduct(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.DeleteCategory(ctx, f.category); err != nil {
		t.Errorf("empty category: %v", err)
	}
	if _, err := f.CreateProduct(ctx, db.CreateProductParams{ID: uuid.New(), CategoryID: &f.category, Name: "P"}); !errors.Is(err, product.ErrUnknownCategory) {
		t.Errorf("unknown category: %v", err)
	}
	if _, err := f.AdjustStock(ctx, p.ID, 1); !errors.Is(err, product.ErrNotFound) {
		t.Errorf("stock of a deleted product: %v", err)
	}
}

func BenchmarkReserve(b *testing.B) {
	f := setup(b)
	p := f.add("P", 1, 1_000_000)
	for b.Loop() {
		if _, err := f.Reserve(context.Background(), uuid.New(), []product.Item{{p.ID, 1}}); err != nil {
			b.Fatal(err)
		}
	}
}
