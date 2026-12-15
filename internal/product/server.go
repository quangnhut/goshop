package product

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/emptypb"
	"google.golang.org/protobuf/types/known/timestamppb"

	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
	"github.com/quangnhut/goshop/internal/platform/apperr"
	"github.com/quangnhut/goshop/internal/product/db"
)

// Server exposes Service over gRPC.
type Server struct {
	productv1.UnimplementedProductServiceServer
	svc *Service
}

// NewServer returns a Server.
func NewServer(svc *Service) *Server { return &Server{svc: svc} }

// ListCategories implements productv1.ProductServiceServer.
func (s *Server) ListCategories(ctx context.Context, _ *productv1.ListCategoriesRequest) (*productv1.ListCategoriesResponse, error) {
	list, err := s.svc.Categories(ctx)
	if err != nil {
		return nil, err
	}
	out := &productv1.ListCategoriesResponse{}
	for _, c := range list {
		out.Categories = append(out.Categories, categoryToProto(c))
	}
	return out, nil
}

// GetCategory implements productv1.ProductServiceServer.
func (s *Server) GetCategory(ctx context.Context, r *productv1.GetCategoryRequest) (*productv1.Category, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return categoryReply(s.svc.Category(ctx, id))
}

// CreateCategory implements productv1.ProductServiceServer.
func (s *Server) CreateCategory(ctx context.Context, r *productv1.CreateCategoryRequest) (*productv1.Category, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	return categoryReply(s.svc.CreateCategory(ctx, db.CreateCategoryParams{ID: id, Name: r.GetName(), Slug: r.GetSlug()}))
}

// UpdateCategory implements productv1.ProductServiceServer.
func (s *Server) UpdateCategory(ctx context.Context, r *productv1.UpdateCategoryRequest) (*productv1.Category, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return categoryReply(s.svc.UpdateCategory(ctx, db.UpdateCategoryParams{ID: id, Name: r.GetName(), Slug: r.GetSlug()}))
}

// DeleteCategory implements productv1.ProductServiceServer.
func (s *Server) DeleteCategory(ctx context.Context, r *productv1.DeleteCategoryRequest) (*emptypb.Empty, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, s.svc.DeleteCategory(ctx, id)
}

// ListProducts implements productv1.ProductServiceServer.
func (s *Server) ListProducts(ctx context.Context, r *productv1.ListProductsRequest) (*productv1.ListProductsResponse, error) {
	if r.GetPage() < 1 || r.GetLimit() < 1 {
		return nil, apperr.Invalid("page and limit must be positive")
	}
	list, total, err := s.svc.Products(ctx, Filter{
		Category: r.Category, MinPrice: r.MinPrice, MaxPrice: r.MaxPrice, Query: r.Query,
		Limit: r.GetLimit(), Offset: (r.GetPage() - 1) * r.GetLimit(),
	})
	if err != nil {
		return nil, err
	}
	out := &productv1.ListProductsResponse{Total: total}
	for _, p := range list {
		out.Products = append(out.Products, toProto(p))
	}
	return out, nil
}

// GetProduct implements productv1.ProductServiceServer.
func (s *Server) GetProduct(ctx context.Context, r *productv1.GetProductRequest) (*productv1.Product, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return reply(s.svc.Product(ctx, id))
}

// CreateProduct implements productv1.ProductServiceServer.
func (s *Server) CreateProduct(ctx context.Context, r *productv1.CreateProductRequest) (*productv1.Product, error) {
	categoryID, err := parseID(r.GetCategoryId())
	if err != nil {
		return nil, err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}
	return reply(s.svc.CreateProduct(ctx, db.CreateProductParams{
		ID: id, CategoryID: &categoryID, Name: r.GetName(), Description: r.GetDescription(), Price: r.GetPrice(), Stock: r.GetStock(),
	}))
}

// UpdateProduct implements productv1.ProductServiceServer.
func (s *Server) UpdateProduct(ctx context.Context, r *productv1.UpdateProductRequest) (*productv1.Product, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	categoryID, err := parseID(r.GetCategoryId())
	if err != nil {
		return nil, err
	}
	return reply(s.svc.UpdateProduct(ctx, db.UpdateProductParams{
		ID: id, CategoryID: &categoryID, Name: r.GetName(), Description: r.GetDescription(), Price: r.GetPrice(),
	}))
}

// DeleteProduct implements productv1.ProductServiceServer.
func (s *Server) DeleteProduct(ctx context.Context, r *productv1.DeleteProductRequest) (*emptypb.Empty, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, s.svc.DeleteProduct(ctx, id)
}

// AdjustStock implements productv1.ProductServiceServer.
func (s *Server) AdjustStock(ctx context.Context, r *productv1.AdjustStockRequest) (*productv1.Product, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return reply(s.svc.AdjustStock(ctx, id, r.GetDelta()))
}

// ReserveStock implements productv1.ProductServiceServer.
func (s *Server) ReserveStock(ctx context.Context, r *productv1.ReserveStockRequest) (*productv1.ReserveStockResponse, error) {
	orderID, err := parseID(r.GetOrderId())
	if err != nil {
		return nil, err
	}
	items := make([]Item, len(r.GetItems()))
	for i, it := range r.GetItems() {
		id, err := parseID(it.GetProductId())
		if err != nil {
			return nil, err
		}
		items[i] = Item{id, it.GetQuantity()}
	}
	lines, err := s.svc.Reserve(ctx, orderID, items)
	if err != nil {
		return nil, err
	}
	out := &productv1.ReserveStockResponse{}
	for _, l := range lines {
		out.Items = append(out.Items, &productv1.ReservedItem{
			ProductId: l.ProductID.String(), Name: l.ProductName, UnitPrice: l.UnitPrice, Quantity: l.Quantity,
		})
	}
	return out, nil
}

// ReleaseStock implements productv1.ProductServiceServer.
func (s *Server) ReleaseStock(ctx context.Context, r *productv1.ReleaseStockRequest) (*emptypb.Empty, error) {
	orderID, err := parseID(r.GetOrderId())
	if err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, s.svc.Release(ctx, orderID)
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, apperr.Invalid("invalid ID")
	}
	return id, nil
}

func categoryToProto(c db.Category) *productv1.Category {
	return &productv1.Category{Id: c.ID.String(), Name: c.Name, Slug: c.Slug}
}

func categoryReply(c db.Category, err error) (*productv1.Category, error) {
	if err != nil {
		return nil, err
	}
	return categoryToProto(c), nil
}

func toProto(p db.Product) *productv1.Product {
	out := &productv1.Product{
		Id: p.ID.String(), Name: p.Name, Description: p.Description, Price: p.Price, Stock: p.Stock,
		CreatedAt: timestamppb.New(p.CreatedAt), UpdatedAt: timestamppb.New(p.UpdatedAt),
	}
	if p.CategoryID != nil {
		out.CategoryId = p.CategoryID.String()
	}
	return out
}

func reply(p db.Product, err error) (*productv1.Product, error) {
	if err != nil {
		return nil, err
	}
	return toProto(p), nil
}
