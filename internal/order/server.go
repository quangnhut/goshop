package order

import (
	"context"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/timestamppb"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	"github.com/quangnhut/goshop/internal/platform/apperr"
)

// Server exposes Service over gRPC.
type Server struct {
	orderv1.UnimplementedOrderServiceServer
	svc *Service
}

// NewServer returns a Server.
func NewServer(svc *Service) *Server { return &Server{svc: svc} }

// CreateOrder implements orderv1.OrderServiceServer.
func (s *Server) CreateOrder(ctx context.Context, r *orderv1.CreateOrderRequest) (*orderv1.Order, error) {
	userID, err := parseID(r.GetUserId())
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
	return reply(s.svc.Create(ctx, userID, r.GetIdempotencyKey(), items))
}

// GetOrder implements orderv1.OrderServiceServer.
func (s *Server) GetOrder(ctx context.Context, r *orderv1.GetOrderRequest) (*orderv1.Order, error) {
	id, owner, err := parseIDs(r.GetId(), r.UserId)
	if err != nil {
		return nil, err
	}
	return reply(s.svc.Get(ctx, id, owner))
}

// ListOrders implements orderv1.OrderServiceServer.
func (s *Server) ListOrders(ctx context.Context, r *orderv1.ListOrdersRequest) (*orderv1.ListOrdersResponse, error) {
	owner, err := parseOwner(r.UserId)
	if err != nil {
		return nil, err
	}
	if r.GetPage() < 1 || r.GetLimit() < 1 {
		return nil, apperr.Invalid("page and limit must be positive")
	}
	list, total, err := s.svc.List(ctx, owner, r.GetLimit(), (r.GetPage()-1)*r.GetLimit())
	if err != nil {
		return nil, err
	}
	out := &orderv1.ListOrdersResponse{Total: total}
	for _, o := range list {
		out.Orders = append(out.Orders, toProto(o))
	}
	return out, nil
}

// CancelOrder implements orderv1.OrderServiceServer.
func (s *Server) CancelOrder(ctx context.Context, r *orderv1.CancelOrderRequest) (*orderv1.Order, error) {
	id, owner, err := parseIDs(r.GetId(), r.UserId)
	if err != nil {
		return nil, err
	}
	return reply(s.svc.Cancel(ctx, id, owner))
}

// ConfirmOrder implements orderv1.OrderServiceServer.
func (s *Server) ConfirmOrder(ctx context.Context, r *orderv1.ConfirmOrderRequest) (*orderv1.Order, error) {
	id, err := parseID(r.GetId())
	if err != nil {
		return nil, err
	}
	return reply(s.svc.Confirm(ctx, id))
}

// ExportOrders implements orderv1.OrderServiceServer.
func (s *Server) ExportOrders(_ *orderv1.ExportOrdersRequest, stream grpc.ServerStreamingServer[orderv1.Order]) error {
	return s.svc.Export(stream.Context(), func(o Order) error { return stream.Send(toProto(o)) })
}

func parseID(s string) (uuid.UUID, error) {
	id, err := uuid.Parse(s)
	if err != nil {
		return uuid.Nil, apperr.Invalid("invalid ID")
	}
	return id, nil
}

func parseOwner(s *string) (*uuid.UUID, error) {
	if s == nil {
		return nil, nil //nolint:nilnil // nil means "any owner"
	}
	id, err := parseID(*s)
	return &id, err
}

func parseIDs(rawID string, rawOwner *string) (id uuid.UUID, owner *uuid.UUID, err error) {
	if id, err = parseID(rawID); err != nil {
		return id, nil, err
	}
	owner, err = parseOwner(rawOwner)
	return id, owner, err
}

func toProto(o Order) *orderv1.Order {
	out := &orderv1.Order{
		Id: o.ID.String(), UserId: o.UserID.String(), Status: o.Status, Total: o.Total, CreatedAt: timestamppb.New(o.CreatedAt),
	}
	for _, it := range o.Items {
		out.Items = append(out.Items, &orderv1.OrderItem{
			ProductId: it.ProductID.String(), Name: it.Name, UnitPrice: it.UnitPrice, Quantity: it.Quantity,
		})
	}
	return out
}

func reply(o Order, err error) (*orderv1.Order, error) {
	if err != nil {
		return nil, err
	}
	return toProto(o), nil
}
