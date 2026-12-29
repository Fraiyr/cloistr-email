package api

import "testing"

// The Inbox shows page 1 first, so page 1 must hold the newest mail.
func TestListOptionsNewestFirst(t *testing.T) {
	cases := []struct{ page, limit, offset int }{{1, 25, 0}, {2, 25, 25}, {3, 10, 20}}
	for _, c := range cases {
		o := listOptions(c.page, c.limit)
		if !o.OrderDesc || o.OrderBy != "created_at" {
			t.Errorf("page %d: order = %q desc=%v, want created_at desc", c.page, o.OrderBy, o.OrderDesc)
		}
		if o.Limit != c.limit || o.Offset != c.offset {
			t.Errorf("page %d: limit/offset = %d/%d, want %d/%d", c.page, o.Limit, o.Offset, c.limit, c.offset)
		}
	}
}
