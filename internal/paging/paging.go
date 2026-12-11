// Package paging is the Panel's opt-in numbered pagination: a list answers its old shape
// unless the request names ?page=, then {items,total,page,limit,pages}.
package paging

import (
	"errors"
	"net/http"
	"strconv"
)

const (
	DefaultLimit = 50
	MaxLimit     = 200
)

// Req is a numbered page request (Page from 1).
type Req struct{ Page, Limit int }

// Parse reads ?page= and ?limit=. ok is false when page is absent: the caller keeps its old answer.
func Parse(r *http.Request) (p Req, ok bool, err error) {
	q := r.URL.Query()
	if q.Get("page") == "" {
		return p, false, nil
	}
	p = Req{Page: 1, Limit: DefaultLimit}
	if p.Page, err = strconv.Atoi(q.Get("page")); err != nil || p.Page < 1 {
		return p, false, errors.New("page must be 1 or more")
	}
	if s := q.Get("limit"); s != "" {
		if p.Limit, err = strconv.Atoi(s); err != nil || p.Limit < 1 || p.Limit > MaxLimit {
			return p, false, errors.New("limit must be 1..200")
		}
	}
	return p, true, nil
}

// Bounds is the [lo,hi) slice of a list of n items for this page (empty past the end).
func (p Req) Bounds(n int) (lo, hi int) {
	lo = min((p.Page-1)*p.Limit, n)
	return lo, min(lo+p.Limit, n)
}

// Body is the paged answer; extra fields (e.g. "upto") are merged in.
func (p Req) Body(items any, total int, extra map[string]any) map[string]any {
	out := map[string]any{"items": items, "total": total, "page": p.Page, "limit": p.Limit, "pages": max(1, (total+p.Limit-1)/p.Limit)}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

// Slice pages an in-memory list.
func Slice[T any](p Req, all []T, extra map[string]any) map[string]any {
	lo, hi := p.Bounds(len(all))
	return p.Body(all[lo:hi], len(all), extra)
}
