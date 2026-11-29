package domain

import "testing"

func TestBackgroundJobKinds(t *testing.T) {
	kinds := BackgroundJobKinds()
	for i, kind := range kinds {
		if BackgroundJobKindIndex(kind) != i {
			t.Fatalf("%s at %d", kind, i)
		}
		if i > 0 && kinds[i-1] >= kind {
			t.Fatalf("kinds not sorted: %v", kinds)
		}
	}
	for _, other := range []string{"", JobInventoryScan, JobSubtitleCacheCleanup, "image_variants"} {
		if BackgroundJobKindIndex(other) != -1 || BackgroundJobClusterWide(other) {
			t.Fatalf("%q is a background kind", other)
		}
	}
	if !BackgroundJobClusterWide(JobWebhookDelivery) || !BackgroundJobClusterWide(JobWatchStatsAggregation) || !BackgroundJobClusterWide(JobSubtitleOCR) || BackgroundJobClusterWide(JobPlaybackProgressFlush) || BackgroundJobClusterWide(JobHistoryTrim) {
		t.Fatal("scope of the background kinds")
	}
	// Every instance sweeps the originals of its own image store directory;
	// the loop above checks its place in the sorted list.
	if BackgroundJobClusterWide(JobImageOriginalSweep) || BackgroundJobKindIndex(JobImageOriginalSweep) < 0 {
		t.Fatalf("image original sweep kind: %v", kinds)
	}
	// The history trim runs on every instance and is not a row of the jobs
	// table it trims.
	if BackgroundJobKindIndex(JobHistoryTrim) < 0 || len(kinds) != 6 {
		t.Fatalf("history trim kind: %v", kinds)
	}
	if got := BackgroundRunOutcomes(); got != [4]string{"succeeded", "failed", "cancelled", "skipped"} {
		t.Fatalf("outcomes %v", got)
	}
}
