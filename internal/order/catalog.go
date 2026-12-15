package order

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
)

// RemoteCatalog is the Catalog backed by product-service.
type RemoteCatalog struct {
	client productv1.ProductServiceClient
}

// NewRemoteCatalog returns a RemoteCatalog.
func NewRemoteCatalog(c productv1.ProductServiceClient) *RemoteCatalog { return &RemoteCatalog{c} }

// Reserve implements Catalog.
func (c *RemoteCatalog) Reserve(ctx context.Context, orderID uuid.UUID, items []Item) ([]Snapshot, error) {
	req := &productv1.ReserveStockRequest{OrderId: orderID.String()}
	for _, it := range items {
		req.Items = append(req.Items, &productv1.StockItem{ProductId: it.ProductID.String(), Quantity: it.Quantity})
	}
	resp, err := c.client.ReserveStock(ctx, req)
	if err != nil {
		return nil, err
	}
	out := make([]Snapshot, len(resp.GetItems()))
	for i, it := range resp.GetItems() {
		id, err := uuid.Parse(it.GetProductId())
		if err != nil {
			return nil, fmt.Errorf("product-service returned a bad ID: %w", err)
		}
		out[i] = Snapshot{ProductID: id, Name: it.GetName(), UnitPrice: it.GetUnitPrice(), Quantity: it.GetQuantity()}
	}
	return out, nil
}

// Release implements Catalog.
func (c *RemoteCatalog) Release(ctx context.Context, orderID uuid.UUID) error {
	_, err := c.client.ReleaseStock(ctx, &productv1.ReleaseStockRequest{OrderId: orderID.String()})
	return err
}
