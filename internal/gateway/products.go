package gateway

import (
	"net/http"
	"time"

	productv1 "github.com/quangnhut/goshop/gen/goshop/product/v1"
)

// CategoryRequest creates or replaces a category.
type CategoryRequest struct {
	Name string `json:"name" validate:"required,max=100" example:"Keyboards"`
	Slug string `json:"slug" validate:"required,max=100,slug" example:"keyboards"`
}

// Category groups products.
type Category struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Slug string `json:"slug"`
}

// CategoryList holds every category.
type CategoryList struct {
	Data []Category `json:"data"`
}

// ProductRequest replaces a product's details. Stock has its own endpoint.
type ProductRequest struct {
	CategoryID  string `json:"category_id" validate:"required,uuid"`
	Name        string `json:"name" validate:"required,max=200" example:"Mechanical keyboard"`
	Description string `json:"description" validate:"max=5000"`
	Price       *int64 `json:"price" validate:"required,min=0,max=1000000000000" example:"1990000"`
}

// NewProductRequest creates a product.
type NewProductRequest struct {
	ProductRequest
	Stock int32 `json:"stock" validate:"min=0,max=1000000" example:"10"`
}

// StockRequest changes stock relative to the current value.
type StockRequest struct {
	Delta int32 `json:"delta" validate:"required,min=-1000000,max=1000000" example:"5"`
}

// Product is an item for sale.
type Product struct {
	ID          string    `json:"id"`
	CategoryID  string    `json:"category_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Price       int64     `json:"price"`
	Stock       int32     `json:"stock"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// listCategories godoc
//
//	@Summary	List categories
//	@Tags		catalog
//	@Produce	json
//	@Success	200	{object}	CategoryList
//	@Router		/categories [get]
func (g *Gateway) listCategories(w http.ResponseWriter, r *http.Request) error {
	resp, err := g.products.ListCategories(r.Context(), &productv1.ListCategoriesRequest{})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, CategoryList{mapAll(resp.GetCategories(), categoryJSON)})
}

// getCategory godoc
//
//	@Summary	Get a category
//	@Tags		catalog
//	@Produce	json
//	@Param		id	path		string	true	"Category ID"
//	@Success	200	{object}	Category
//	@Failure	404	{object}	ErrorResponse
//	@Router		/categories/{id} [get]
func (g *Gateway) getCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	c, err := g.products.GetCategory(r.Context(), &productv1.GetCategoryRequest{Id: id})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, categoryJSON(c))
}

// createCategory godoc
//
//	@Summary	Create a category (admin)
//	@Tags		catalog
//	@Accept		json
//	@Produce	json
//	@Security	Bearer
//	@Param		body	body		CategoryRequest	true	"Category"
//	@Success	201		{object}	Category
//	@Failure	400		{object}	ErrorResponse
//	@Failure	403		{object}	ErrorResponse
//	@Failure	409		{object}	ErrorResponse
//	@Router		/categories [post]
func (g *Gateway) createCategory(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[CategoryRequest](w, r)
	if err != nil {
		return err
	}
	c, err := g.products.CreateCategory(r.Context(), &productv1.CreateCategoryRequest{Name: in.Name, Slug: in.Slug})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, categoryJSON(c))
}

// updateCategory godoc
//
//	@Summary	Replace a category (admin)
//	@Tags		catalog
//	@Accept		json
//	@Produce	json
//	@Security	Bearer
//	@Param		id		path		string			true	"Category ID"
//	@Param		body	body		CategoryRequest	true	"Category"
//	@Success	200		{object}	Category
//	@Failure	400		{object}	ErrorResponse
//	@Failure	403		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Failure	409		{object}	ErrorResponse
//	@Router		/categories/{id} [put]
func (g *Gateway) updateCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[CategoryRequest](w, r)
	if err != nil {
		return err
	}
	c, err := g.products.UpdateCategory(r.Context(), &productv1.UpdateCategoryRequest{Id: id, Name: in.Name, Slug: in.Slug})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, categoryJSON(c))
}

// deleteCategory godoc
//
//	@Summary	Delete an empty category (admin)
//	@Tags		catalog
//	@Security	Bearer
//	@Param		id	path	string	true	"Category ID"
//	@Success	204
//	@Failure	403	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Failure	409	{object}	ErrorResponse
//	@Router		/categories/{id} [delete]
func (g *Gateway) deleteCategory(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := g.products.DeleteCategory(r.Context(), &productv1.DeleteCategoryRequest{Id: id}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// listProducts godoc
//
//	@Summary	Search products
//	@Tags		catalog
//	@Produce	json
//	@Param		category	query		string	false	"Category slug"
//	@Param		min_price	query		int		false	"Lowest price"
//	@Param		max_price	query		int		false	"Highest price"
//	@Param		q			query		string	false	"Part of the name"
//	@Param		page		query		int		false	"Page, from 1"
//	@Param		limit		query		int		false	"Page size, up to 100"
//	@Success	200			{object}	Page[Product]
//	@Failure	400			{object}	ErrorResponse
//	@Router		/products [get]
func (g *Gateway) listProducts(w http.ResponseWriter, r *http.Request) error {
	q := newQuery(r)
	page, limit := q.page()
	req := &productv1.ListProductsRequest{
		Category: q.string("category", 100), Query: q.string("q", 100),
		MinPrice: q.int("min_price", 0, maxPrice), MaxPrice: q.int("max_price", 0, maxPrice),
		Page: page, Limit: limit,
	}
	if err := q.err(); err != nil {
		return err
	}
	resp, err := g.products.ListProducts(r.Context(), req)
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, Page[Product]{mapAll(resp.GetProducts(), productJSON), page, limit, resp.GetTotal()})
}

// getProduct godoc
//
//	@Summary	Get a product
//	@Tags		catalog
//	@Produce	json
//	@Param		id	path		string	true	"Product ID"
//	@Success	200	{object}	Product
//	@Failure	404	{object}	ErrorResponse
//	@Router		/products/{id} [get]
func (g *Gateway) getProduct(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	p, err := g.products.GetProduct(r.Context(), &productv1.GetProductRequest{Id: id})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, productJSON(p))
}

// createProduct godoc
//
//	@Summary	Create a product (admin)
//	@Tags		catalog
//	@Accept		json
//	@Produce	json
//	@Security	Bearer
//	@Param		body	body		NewProductRequest	true	"Product"
//	@Success	201		{object}	Product
//	@Failure	400		{object}	ErrorResponse
//	@Failure	403		{object}	ErrorResponse
//	@Router		/products [post]
func (g *Gateway) createProduct(w http.ResponseWriter, r *http.Request) error {
	in, err := decode[NewProductRequest](w, r)
	if err != nil {
		return err
	}
	p, err := g.products.CreateProduct(r.Context(), &productv1.CreateProductRequest{
		CategoryId: in.CategoryID, Name: in.Name, Description: in.Description, Price: *in.Price, Stock: in.Stock,
	})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusCreated, productJSON(p))
}

// updateProduct godoc
//
//	@Summary	Replace a product's details (admin)
//	@Tags		catalog
//	@Accept		json
//	@Produce	json
//	@Security	Bearer
//	@Param		id		path		string			true	"Product ID"
//	@Param		body	body		ProductRequest	true	"Product"
//	@Success	200		{object}	Product
//	@Failure	400		{object}	ErrorResponse
//	@Failure	403		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Router		/products/{id} [put]
func (g *Gateway) updateProduct(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[ProductRequest](w, r)
	if err != nil {
		return err
	}
	p, err := g.products.UpdateProduct(r.Context(), &productv1.UpdateProductRequest{
		Id: id, CategoryId: in.CategoryID, Name: in.Name, Description: in.Description, Price: *in.Price,
	})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, productJSON(p))
}

// deleteProduct godoc
//
//	@Summary	Delete a product (admin)
//	@Tags		catalog
//	@Security	Bearer
//	@Param		id	path	string	true	"Product ID"
//	@Success	204
//	@Failure	403	{object}	ErrorResponse
//	@Failure	404	{object}	ErrorResponse
//	@Router		/products/{id} [delete]
func (g *Gateway) deleteProduct(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	if _, err := g.products.DeleteProduct(r.Context(), &productv1.DeleteProductRequest{Id: id}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// adjustStock godoc
//
//	@Summary	Add or remove stock (admin)
//	@Tags		catalog
//	@Accept		json
//	@Produce	json
//	@Security	Bearer
//	@Param		id		path		string			true	"Product ID"
//	@Param		body	body		StockRequest	true	"Change"
//	@Success	200		{object}	Product
//	@Failure	400		{object}	ErrorResponse
//	@Failure	403		{object}	ErrorResponse
//	@Failure	404		{object}	ErrorResponse
//	@Failure	409		{object}	ErrorResponse	"Stock would become negative"
//	@Router		/products/{id}/stock [post]
func (g *Gateway) adjustStock(w http.ResponseWriter, r *http.Request) error {
	id, err := pathID(r)
	if err != nil {
		return err
	}
	in, err := decode[StockRequest](w, r)
	if err != nil {
		return err
	}
	p, err := g.products.AdjustStock(r.Context(), &productv1.AdjustStockRequest{Id: id, Delta: in.Delta})
	if err != nil {
		return err
	}
	return writeJSON(w, http.StatusOK, productJSON(p))
}

func categoryJSON(c *productv1.Category) Category {
	return Category{ID: c.GetId(), Name: c.GetName(), Slug: c.GetSlug()}
}

func productJSON(p *productv1.Product) Product {
	return Product{
		ID: p.GetId(), CategoryID: p.GetCategoryId(), Name: p.GetName(), Description: p.GetDescription(),
		Price: p.GetPrice(), Stock: p.GetStock(), CreatedAt: p.GetCreatedAt().AsTime(), UpdatedAt: p.GetUpdatedAt().AsTime(),
	}
}

// mapAll converts a slice. An empty input gives [] in JSON, never null.
func mapAll[In, Out any](in []In, fn func(In) Out) []Out {
	out := make([]Out, len(in))
	for i, v := range in {
		out[i] = fn(v)
	}
	return out
}
