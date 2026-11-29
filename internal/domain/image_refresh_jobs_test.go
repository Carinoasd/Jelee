package domain

import (
	"strings"
	"testing"
	"time"
)

func TestImageFetchRetryDelayDoublesToCap(t *testing.T) {
	for _, c := range []struct {
		failures  int
		permanent bool
		want      time.Duration
	}{
		{1, false, time.Hour}, {2, false, 2 * time.Hour}, {4, false, 8 * time.Hour}, {8, false, 128 * time.Hour}, {9, false, 7 * 24 * time.Hour}, {1000000, false, 7 * 24 * time.Hour},
		{1, true, 24 * time.Hour}, {2, true, 48 * time.Hour}, {5, true, 16 * 24 * time.Hour}, {6, true, 30 * 24 * time.Hour}, {0, true, 24 * time.Hour},
	} {
		if got := ImageFetchRetryDelay(c.failures, c.permanent); got != c.want {
			t.Fatalf("delay(%d,%t)=%s want %s", c.failures, c.permanent, got, c.want)
		}
	}
}

func TestValidImageRefreshResult(t *testing.T) {
	candidate := ImageRefreshCandidate{ImageID: "00000000-0000-4000-8000-000000000001", ItemID: "00000000-0000-4000-8000-000000000002", URL: "https://img.example/a.jpg"}
	content := &ItemImageContent{SHA256: make([]byte, 32), Format: "png", Bytes: 10, FetchedAt: time.Now()}
	failure := &ImageFetchFailure{Reason: ImageFetchNotFound, Status: 404, Permanent: true}
	valid := []ImageRefreshResult{
		{Candidate: candidate, Content: content},
		{Candidate: candidate, Deferred: true},
		{Candidate: candidate, Failure: failure, Failures: 1, RetryDelay: time.Hour},
	}
	for _, r := range valid {
		if !ValidImageRefreshResult(r) {
			t.Fatalf("rejected %+v", r)
		}
	}
	bad := candidate
	bad.URL = "http://img.example/a.jpg"
	invalid := []ImageRefreshResult{
		{Candidate: candidate},
		{Candidate: candidate, Content: content, Deferred: true},
		{Candidate: bad, Deferred: true},
		{Candidate: candidate, Content: &ItemImageContent{Format: "png"}},
		{Candidate: candidate, Failure: &ImageFetchFailure{Reason: "boom"}, Failures: 1, RetryDelay: time.Hour},
		{Candidate: candidate, Failure: &ImageFetchFailure{Reason: ImageFetchTimeout, Status: 42}, Failures: 1, RetryDelay: time.Hour},
		{Candidate: candidate, Failure: failure, Failures: 0, RetryDelay: time.Hour},
		{Candidate: candidate, Failure: failure, Failures: 1},
		{Candidate: candidate, Failure: failure, Failures: 1, RetryDelay: 31 * 24 * time.Hour},
	}
	for i, r := range invalid {
		if ValidImageRefreshResult(r) {
			t.Fatalf("accepted invalid result %d", i)
		}
	}
	if text := failure.Error(); !strings.Contains(text, "not_found") || !strings.Contains(text, "404") || candidate.String() != candidate.GoString() || strings.Contains(candidate.String(), "img.example") {
		t.Fatal("unsafe text", text)
	}
}

// G40.7: a library file candidate carries the row and the file version the
// scan recorded; Changed is only for such a candidate.
func TestValidImageRefreshFileCandidate(t *testing.T) {
	size, modified := int64(3), int64(7)
	file := func() *ItemImage {
		return &ItemImage{ID: "00000000-0000-4000-8000-000000000001", ItemID: "00000000-0000-4000-8000-000000000002", LibraryID: "00000000-0000-4000-8000-000000000003",
			Type: "Profile", Index: 4, SourceKind: ImageSourceLocal, RootID: "00000000-0000-4000-8000-000000000004", RootPath: "/media",
			RelativePath: "Movie/.actors/Jane_Doe.jpg", SourceSize: &size, SourceModifiedUnixNano: &modified}
	}
	candidate := ImageRefreshCandidate{ImageID: "00000000-0000-4000-8000-000000000001", ItemID: "00000000-0000-4000-8000-000000000002", File: file()}
	if !ValidImageRefreshCandidate(candidate) || !ValidImageRefreshResult(ImageRefreshResult{Candidate: candidate, Changed: true}) {
		t.Fatal("file candidate rejected")
	}
	for name, change := range map[string]func(*ImageRefreshCandidate){
		"url too":      func(c *ImageRefreshCandidate) { c.URL = "https://img.example/a.jpg" },
		"other row":    func(c *ImageRefreshCandidate) { c.File.ID = "00000000-0000-4000-8000-000000000009" },
		"remote kind":  func(c *ImageRefreshCandidate) { c.File.SourceKind = ImageSourceRemote },
		"no stamp":     func(c *ImageRefreshCandidate) { c.File.SourceSize = nil },
		"not an image": func(c *ImageRefreshCandidate) { c.File.RelativePath = "Movie/movie.nfo" },
		"escape":       func(c *ImageRefreshCandidate) { c.File.RelativePath = "../poster.jpg" },
		"no root path": func(c *ImageRefreshCandidate) { c.File.RootPath = "" },
	} {
		c := candidate
		c.File = file()
		change(&c)
		if ValidImageRefreshCandidate(c) {
			t.Fatal("accepted", name)
		}
	}
	if ValidImageRefreshResult(ImageRefreshResult{Candidate: candidate, Changed: true, Deferred: true}) {
		t.Fatal("two outcomes accepted")
	}
}

// G40.1: Profile is a gallery of cast headshots; other single types stay
// single.
func TestProfileIsAGallery(t *testing.T) {
	if !ValidItemImageSlot("Profile", 127) || !ValidItemImageSlot("Profile", ItemImageMaxIndex) || ValidItemImageSlot("Primary", 1) || ValidItemImageSlot("Thumb", 3) {
		t.Fatal("gallery types")
	}
}
