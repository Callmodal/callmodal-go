package callmodal

import (
	"context"
	"iter"
	"net/http"
	"net/url"
)

// Page is one page of a cursor-paginated list (specs/31 section 2).
type Page[T any] struct {
	// Data holds the items of this page.
	Data []T
	// HasMore reports whether another page follows.
	HasMore bool
	// NextCursor is the cursor of the next page, empty on the last page.
	NextCursor string
}

// pageFetcher requests the page that starts at cursor ("" for the first page).
type pageFetcher[T any] func(ctx context.Context, cursor string) (*Page[T], error)

// Pager walks every item of every page of a list, requesting pages lazily. Use it like a scanner:
//
//	pager := client.Agents.List(ctx, nil)
//	for pager.Next() {
//		agent := pager.Current()
//		...
//	}
//	if err := pager.Err(); err != nil { ... }
//
// or with a range loop over All. A Pager is not safe for concurrent use.
type Pager[T any] struct {
	ctx     context.Context
	fetch   pageFetcher[T]
	page    *Page[T]
	index   int
	current T
	err     error
	started bool
	done    bool
}

func newPager[T any](ctx context.Context, fetch pageFetcher[T]) *Pager[T] {
	return &Pager[T]{ctx: ctx, fetch: fetch}
}

// Next advances to the next item, fetching the next page when the current one is used up. It returns false at
// the end of the list or on an error (see Err).
func (p *Pager[T]) Next() bool {
	for {
		if p.err != nil || p.done && (p.page == nil || p.index >= len(p.page.Data)) {
			return false
		}
		if p.page != nil && p.index < len(p.page.Data) {
			p.current = p.page.Data[p.index]
			p.index++
			return true
		}
		if p.started && (p.page == nil || !p.page.HasMore || p.page.NextCursor == "") {
			p.done = true
			return false
		}
		cursor := ""
		if p.page != nil {
			cursor = p.page.NextCursor
		}
		page, err := p.fetch(p.ctx, cursor)
		p.started = true
		if err != nil {
			p.err = err
			return false
		}
		p.page = page
		p.index = 0
		if len(page.Data) == 0 {
			p.done = true
			return false
		}
	}
}

// Current returns the item Next moved to.
func (p *Pager[T]) Current() T { return p.current }

// Err returns the error that stopped the iteration, if any.
func (p *Pager[T]) Err() error { return p.err }

// Page returns the page the current item belongs to (nil before the first call to Next).
func (p *Pager[T]) Page() *Page[T] { return p.page }

// All ranges over every remaining item; an error is yielded once, as the last pair:
//
//	for agent, err := range client.Agents.List(ctx, nil).All() {
//		if err != nil { return err }
//		...
//	}
func (p *Pager[T]) All() iter.Seq2[T, error] {
	return func(yield func(T, error) bool) {
		for p.Next() {
			if !yield(p.current, nil) {
				return
			}
		}
		if p.err != nil {
			var zero T
			yield(zero, p.err)
		}
	}
}

// Collect reads every remaining item into a slice.
func (p *Pager[T]) Collect() ([]T, error) {
	var out []T
	for p.Next() {
		out = append(out, p.current)
	}
	return out, p.err
}

// newEnvelopePager pages an envelope list: {"data": [...], "pagination": {"next_cursor", "has_more"}}, re-sending
// the same parameters with cursor = next_cursor.
func newEnvelopePager[T any](ctx context.Context, c *Client, r *request, opts []RequestOption) *Pager[T] {
	return newPager(ctx, func(ctx context.Context, cursor string) (*Page[T], error) {
		var body struct {
			Data       []T `json:"data"`
			Pagination *struct {
				NextCursor *string `json:"next_cursor"`
				HasMore    bool    `json:"has_more"`
			} `json:"pagination"`
		}
		if err := c.doJSON(ctx, withCursor(r, cursor), &body, false, opts); err != nil {
			return nil, err
		}
		page := &Page[T]{Data: body.Data}
		if body.Pagination != nil && body.Pagination.NextCursor != nil {
			page.NextCursor = *body.Pagination.NextCursor
			page.HasMore = body.Pagination.HasMore && page.NextCursor != ""
		}
		return page, nil
	})
}

// withCursor copies r and adds `cursor` to its query (parameters are encoded first, then the cursor wins).
func withCursor(r *request, cursor string) *request {
	if cursor == "" {
		return r
	}
	copied := *r
	copied.params = cursorParams{inner: r.params, cursor: cursor}
	return &copied
}

// cursorParams wraps a parameter struct and overrides its cursor.
type cursorParams struct {
	inner  any
	cursor string
}

func encodeAnyParams(params any) (url.Values, http.Header, error) {
	if cp, ok := params.(cursorParams); ok {
		q, h, err := encodeParams(cp.inner)
		if err != nil {
			return nil, nil, err
		}
		q.Set("cursor", cp.cursor)
		return q, h, nil
	}
	return encodeParams(params)
}

// ListAll walks every call of GET /v1/calls (calls_list), following next_cursor with the same filters; Limit is
// the page size. It stops on a page without calls.
func (s *CallsService) ListAll(ctx context.Context, params *CallsListParams, opts ...RequestOption) *Pager[CallListItem] {
	return newPager(ctx, func(ctx context.Context, cursor string) (*Page[CallListItem], error) {
		req := &request{method: http.MethodGet, path: "/v1/calls", operationID: "calls_list", params: params}
		var body CallListResponse
		if err := s.c.doJSON(ctx, withCursor(req, cursor), &body, false, opts); err != nil {
			return nil, err
		}
		page := &Page[CallListItem]{Data: body.Calls}
		if body.NextCursor != nil && *body.NextCursor != "" && len(body.Calls) > 0 {
			page.NextCursor = *body.NextCursor
			page.HasMore = true
		}
		return page, nil
	})
}
