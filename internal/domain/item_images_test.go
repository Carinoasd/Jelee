package domain

import "testing"

// Only local and NFO rows that name a library file are read in place; every
// other row, an NFO URL row included, is served from the image store and
// keeps its stored original from being reclaimed (G40.5).
func TestItemImageStoreBacked(t *testing.T) {
	for _, c := range []struct {
		kind    string
		hasRoot bool
		want    bool
	}{
		{ImageSourceLocal, true, false},
		{ImageSourceNFO, true, false},
		{ImageSourceNFO, false, true},
		{ImageSourceRemote, false, true},
		{ImageSourceEmbedded, true, true},
		{ImageSourceUpload, false, true},
		// Shapes the schema refuses still classify conservatively: only a
		// library file row is not store-backed.
		{ImageSourceLocal, false, true},
		{ImageSourceRemote, true, true},
		{ImageSourceUpload, true, true},
	} {
		if got := ItemImageStoreBacked(c.kind, c.hasRoot); got != c.want {
			t.Errorf("ItemImageStoreBacked(%q, %t) = %t, want %t", c.kind, c.hasRoot, got, c.want)
		}
	}
	if ImageOriginalReferenceLimit < 128 {
		t.Fatal("a reference query must hold one store batch")
	}
}
