package domain

import (
	"fmt"
	"strings"
	"testing"
)

func TestValidBrowseQuery(t *testing.T) {
	const parent = "12345678-1234-4234-8234-123456789abc"
	good := BrowseQuery{Scope: BrowseParentRecursive, ParentID: parent, LibraryID: parent, Kinds: []string{"Movie", "Episode"}, SearchTerm: "名字",
		Sort: []BrowseSort{{Key: BrowseSortName}, {Key: BrowseSortPremiereDate, Descending: true}, {Key: BrowseSortProductionYear}}, Offset: BrowseOffsetMax, Limit: BrowseLimitMax}
	if !ValidBrowseQuery(good) || !ValidBrowseQuery(BrowseQuery{Limit: 1}) {
		t.Fatal("valid query refused")
	}
	for name, change := range map[string]func(*BrowseQuery){
		"all with parent":   func(q *BrowseQuery) { q.Scope = BrowseAll },
		"parent missing":    func(q *BrowseQuery) { q.ParentID = "" },
		"parent malformed":  func(q *BrowseQuery) { q.ParentID = strings.ToUpper(parent) },
		"unknown scope":     func(q *BrowseQuery) { q.Scope = 7 },
		"library malformed": func(q *BrowseQuery) { q.LibraryID = strings.ToUpper(parent) },
		"library garbage":   func(q *BrowseQuery) { q.LibraryID = "x' OR true" },
		"negative offset":   func(q *BrowseQuery) { q.Offset = -1 },
		"offset too large":  func(q *BrowseQuery) { q.Offset = BrowseOffsetMax + 1 },
		"zero limit":        func(q *BrowseQuery) { q.Limit = 0 },
		"limit too large":   func(q *BrowseQuery) { q.Limit = BrowseLimitMax + 1 },
		"unknown kind":      func(q *BrowseQuery) { q.Kinds = []string{"Audio"} },
		"lower-case kind":   func(q *BrowseQuery) { q.Kinds = []string{"movie"} },
		"too many kinds":    func(q *BrowseQuery) { q.Kinds = []string{"Movie", "Movie", "Movie", "Movie", "Movie", "Movie"} },
		"unknown sort":      func(q *BrowseQuery) { q.Sort = []BrowseSort{{Key: "id; DROP TABLE items"}} },
		"too many sorts": func(q *BrowseQuery) {
			q.Sort = append(q.Sort, BrowseSort{Key: BrowseSortName}, BrowseSort{Key: BrowseSortName})
		},
		"long search":   func(q *BrowseQuery) { q.SearchTerm = strings.Repeat("字", BrowseSearchMax+1) },
		"invalid utf8":  func(q *BrowseQuery) { q.SearchTerm = "\xff" },
		"nul in search": func(q *BrowseQuery) { q.SearchTerm = "a\x00" },
	} {
		q := good
		q.Sort = append([]BrowseSort(nil), good.Sort...)
		change(&q)
		if ValidBrowseQuery(q) {
			t.Errorf("%s accepted", name)
		}
	}
}

// A listing of known items (IDs) reads at most BrowseLimitMax well-formed
// identifiers of the whole catalog, never below a parent.
func TestValidBrowseQueryIDs(t *testing.T) {
	const a, b = "12345678-1234-4234-8234-123456789abc", "22345678-1234-4234-8234-123456789abc"
	ids := make([]string, BrowseLimitMax)
	for i := range ids {
		ids[i] = fmt.Sprintf("12345678-1234-4234-8234-%012x", i)
	}
	for name, q := range map[string]BrowseQuery{
		"two":     {IDs: []string{a, b}, Kinds: []string{"Season", "Episode"}, Limit: 2},
		"maximum": {IDs: ids, Limit: BrowseLimitMax},
	} {
		if !ValidBrowseQuery(q) {
			t.Errorf("%s refused", name)
		}
	}
	for name, q := range map[string]BrowseQuery{
		"too many":    {IDs: append(append([]string(nil), ids...), b), Limit: BrowseLimitMax},
		"malformed":   {IDs: []string{a, strings.ToUpper(b)}, Limit: 2},
		"garbage":     {IDs: []string{"x' OR true"}, Limit: 1},
		"empty":       {IDs: []string{""}, Limit: 1},
		"with parent": {Scope: BrowseParent, ParentID: a, IDs: []string{b}, Limit: 1},
		"recursive":   {Scope: BrowseParentRecursive, ParentID: a, IDs: []string{b}, Limit: 1},
	} {
		if ValidBrowseQuery(q) {
			t.Errorf("%s accepted", name)
		}
	}
}

// The numbered and date-added orders and the played filter are valid
// listing requests (P1-1); an unknown key still is not.
func TestValidBrowseQueryShowKeys(t *testing.T) {
	played := false
	q := BrowseQuery{Limit: 20, Played: &played, Sort: []BrowseSort{{Key: BrowseSortDateAdded, Descending: true}, {Key: BrowseSortNumbered, Descending: true},
		{Key: BrowseSortProductionYear, Descending: true}, {Key: BrowseSortName}}}
	if !ValidBrowseQuery(q) {
		t.Fatal("show keys refused")
	}
	q.Sort = []BrowseSort{{Key: "indexNumber"}}
	if ValidBrowseQuery(q) {
		t.Fatal("unknown key accepted")
	}
}
