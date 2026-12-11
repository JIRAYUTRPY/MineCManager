package paging

import (
	"net/http/httptest"
	"testing"
)

func TestParseAndBounds(t *testing.T) {
	if _, ok, err := Parse(httptest.NewRequest("GET", "/x?limit=5", nil)); ok || err != nil {
		t.Fatal("no page must keep the old answer")
	}
	for _, bad := range []string{"page=0", "page=x", "page=1&limit=0", "page=1&limit=201"} {
		if _, _, err := Parse(httptest.NewRequest("GET", "/x?"+bad, nil)); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	p, ok, err := Parse(httptest.NewRequest("GET", "/x?page=3", nil))
	if !ok || err != nil || p.Limit != DefaultLimit {
		t.Fatal(p, ok, err)
	}
	if lo, hi := p.Bounds(120); lo != 100 || hi != 120 {
		t.Fatal(lo, hi)
	}
	if lo, hi := p.Bounds(10); lo != 10 || hi != 10 {
		t.Fatal("past the end must be empty", lo, hi)
	}
	b := Slice(Req{Page: 2, Limit: 2}, []int{1, 2, 3, 4, 5}, map[string]any{"upto": 5})
	if b["total"] != 5 || b["pages"] != 3 || len(b["items"].([]int)) != 2 || b["items"].([]int)[0] != 3 || b["upto"] != 5 {
		t.Fatal(b)
	}
}
