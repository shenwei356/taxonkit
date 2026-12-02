package cmd

import "testing"

// Archives may mix a dense range of TaxIds with sparse, high custom TaxIds.
func TestLabelHistoryMixedTaxids(t *testing.T) {
	const high uint32 = 4_000_000_000
	h := labelHistory{
		sparse: make(map[uint32]labelPeriod),
		older:  make(map[uint32][]labelPeriod),
	}
	for _, id := range []uint32{0, 1, 3, high} {
		h.record(id, 0, []byte("old"))
	}
	h.packDense()
	if len(h.dense) != 4 || len(h.sparse) != 1 {
		t.Fatalf("unexpected initial storage: %d indexed slots, %d sparse TaxIds", len(h.dense), len(h.sparse))
	}

	// Fill the hole at 2 with an empty label, add new IDs past the indexed
	// range, and update both a low and a high TaxId.
	for _, id := range []uint32{1, 4, 5, 7, high} {
		h.record(id, 1, []byte("new"))
	}
	h.record(2, 1, nil)
	h.packDense()
	h.record(2, 2, []byte("named"))
	h.record(3, 2, []byte("returned"))
	if len(h.dense) != 8 || len(h.sparse) != 1 || h.size != 8 {
		t.Fatalf("unexpected expanded storage: %d indexed slots, %d sparse, %d total", len(h.dense), len(h.sparse), h.size)
	}
	for _, tc := range []struct {
		id      uint32
		version int16
		want    string
	}{
		{1, 0, "old"}, {1, 1, "new"}, {high, 0, "old"}, {high, 1, "new"},
		{2, 1, ""}, {2, 2, "named"}, {3, 0, "old"}, {3, 1, ""}, {3, 2, "returned"},
		{7, 0, ""}, {7, 1, "new"},
	} {
		if got := h.at(tc.id, tc.version); got != tc.want {
			t.Errorf("TaxId %d, archive %d: got %q, want %q", tc.id, tc.version, got, tc.want)
		}
	}
}
