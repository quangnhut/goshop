package gateway

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	orderv1 "github.com/quangnhut/goshop/gen/goshop/order/v1"
	"github.com/quangnhut/goshop/internal/platform/auth"
)

// OrderRequest places an order.
type OrderRequest struct {
	Items []OrderLine `json:"items" validate:"required,min=1,max=50,dive"`
}

// OrderLine is a quantity of one product.
type OrderLine struct {
	ProductID string `json:"product_id" validate:"required,uuid"`
	Quantity  int32  `json:"quantity" validate:"min=1,max=1000" example:"1"`
}

// Order is a customer's order.
type Order struct {
	ID        string      `json:"id"`
	UserID    string      `json:"user_id"`
	Status    string      `json:"status" enums:"pending,placed,confirmed,rejected,cancelling,cancelled"`
	Total     int64       `json:"total"`
	Items     []OrderItem `json:"items"`
	CreatedAt time.Time   `json:"created_at"`
}

// OrderItem is a line with the name and price at the time of sale.
type OrderItem struct {
	ProductID string `json:"product_id"`
	Name      string `json:"name"`
	UnitPrice int64  `json:"unit_price"`
	Quantity  int32  `json:"quantity"`
}

// createOrder godoc
//
//	@Summary		Place an order
//	@Description	Send a unique Idempotency-Key and repeat it when retrying, so that a lost response never orders twice.
//	@Tags			orders
//	@Accept			json
//	@Produce		json
//	@Security		Bearer
//	@Param			Idempotency-Key	header		string			false	"Unique key, up to 100 characters"
//	@Param			body			body		OrderRequest	true	"Order"
//	@Success		201				{object}	Order
//	@Failure		400				{object}	ErrorResponse
//	@Failure		401				{object}	ErrorResponse
//	@Failure		404				{object}	ErrorResponse	"Unknown product"
//	@Failure		409				{object}	ErrorResponse	"Not enough stock"
//	@Router			/orders [post]
func (g *Gateway) createOrder(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[OrderRequest](w, r)
	if err != nil {
		return err
	}
	key := r.Header.Get("Idempotency-Key")
	if len(key) > 100 {
		return invalidInput{"Idempotency-Key": "must be at most 100 bytes"}
	}
	if key == "" {
		key = uuid.NewString() // still protects our own internal retries
	}
	req := &orderv1.CreateOrderRequest{UserId: identity(r.Context()).UserID, IdempotencyKey: key}
	for _, it := range in.Items {
		req.Items = append(req.Items, &orderv1.NewOrderItem{ProductId: it.ProductID, Quantity: it.Quantity})
	}
	o, err := g.orders.CreateOrder(r.Context(), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, orderJSON(o))
}

// listOrders godoc
//
//	@Summary		List orders, newest first
//	@Description	Customers see their own orders, admins see all of them.
//	@Tags			orders
//	@Produce		json
//	@Security		Bearer
//	@Param			page	query		int	false	"Page, from 1"
//	@Param			limit	query		int	false	"Page size, up to 100"
//	@Success		200		{object}	Page[Order]
//	@Failure		400		{object}	ErrorResponse
//	@Failure		401		{object}	ErrorResponse
//	@Router			/orders [get]
func (g *Gateway) listOrders(w http.ResponseWriter, r *http.Request) error {
	q := newQuery(r)
	page, limit := q.page()
	if err := q.err(); err != nil {
		return err
	}
	resp, err := g.orders.ListOrders(r.Context(), &orderv1.ListOrdersRequest{UserId: owner(r), Page: page, Limit: limit})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, Page[Order]{mapAll(resp.GetOrders(), orderJSON), page, limit, resp.GetTotal()})
}

// getOrder godoc
//
//	@Summary	Get an order
//	@Tags		orders
//	@Produce	json
//	@Security	Bearer
//	@Param		id	path		string	true	"Order ID"
//	@Success	200	{object}	Order
//	@Failure	401	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Router		/orders/{id} [get]
func (g *Gateway) getOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	o, err := g.orders.GetOrder(r.Context(), &orderv1.GetOrderRequest{Id: id, UserId: owner(r)})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, orderJSON(o))
}

// cancelOrder godoc
//
//	@Summary		Cancel an order and return its stock
//	@Description	The status is "cancelling" until the stock has been returned.
//	@Tags			orders
//	@Produce		json
//	@Security		Bearer
//	@Param			id	path		string	true	"Order ID"
//	@Success		200	{object}	Order
//	@Failure		401	{object}	ErrorResponse
//	@Failure		404	{object}	ErrorResponse
//	@Failure		409	{object}	ErrorResponse
//	@Router			/orders/{id}/cancel [post]
func (g *Gateway) cancelOrder(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	o, err := g.orders.CancelOrder(r.Context(), &orderv1.CancelOrderRequest{Id: id, UserId: owner(r)})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, orderJSON(o))
}

// exportOrders godoc
//
//	@Summary	Download every order as CSV (admin)
//	@Tags		orders
//	@Produce	text/csv
//	@Security	Bearer
//	@Success	200	{string}	string	"CSV file"
//	@Failure	403	{object}	ErrorResponse
//	@Router		/admin/orders/export [get]
func (g *Gateway) exportOrders(w http.ResponseWriter, r *http.Request) error {
	stream, err := g.orders.ExportOrders(r.Context(), &orderv1.ExportOrdersRequest{})
	if err != nil {
		return err
	}
	// Wait for the first order, so that an early failure still gets a proper error response.
	o, err := stream.Recv()
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if err := http.NewResponseController(w).SetWriteDeadline(time.Time{}); err != nil {
		return fmt.Errorf("lift write deadline: %w", err)
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", `attachment; filename="orders.csv"`)
	out := csv.NewWriter(w)
	_ = out.Write([]string{"id", "user_id", "status", "total", "lines", "created_at"}) // errors surface in out.Error
	for ; err == nil; o, err = stream.Recv() {
		_ = out.Write([]string{
			o.GetId(), o.GetUserId(), o.GetStatus(), strconv.FormatInt(o.GetTotal(), 10),
			strconv.Itoa(len(o.GetItems())), o.GetCreatedAt().AsTime().Format(time.RFC3339),
		})
	}
	out.Flush()
	if !errors.Is(err, io.EOF) || out.Error() != nil {
		slog.ErrorContext(r.Context(), "export interrupted", "error", errors.Join(err, out.Error()))
		// The 200 is already sent. Aborting the connection tells the client that
		// the file is incomplete.
		panic(http.ErrAbortHandler)
	}
	return nil
}

// owner limits customers to their own orders. Admins get nil, which means all.
func owner(r *http.Request) *string {
	id := identity(r.Context())
	if id.Role == auth.RoleAdmin {
		return nil
	}
	return &id.UserID
}

func orderJSON(o *orderv1.Order) Order {
	return Order{
		ID: o.GetId(), UserID: o.GetUserId(), Status: o.GetStatus(), Total: o.GetTotal(), CreatedAt: o.GetCreatedAt().AsTime(),
		Items: mapAll(o.GetItems(), func(it *orderv1.OrderItem) OrderItem {
			return OrderItem{ProductID: it.GetProductId(), Name: it.GetName(), UnitPrice: it.GetUnitPrice(), Quantity: it.GetQuantity()}
		}),
	}
}
