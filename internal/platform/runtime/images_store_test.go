package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MoYuanCN/Jelee/internal/platform/config"
	"github.com/MoYuanCN/Jelee/internal/platform/logging"
)

// imageStoreRootsFake answers the library root listing of openImageStore.
type imageStoreRootsFake []string

func (f imageStoreRootsFake) ListLibraryRootPaths(context.Context, int) ([]string, error) {
	return f, nil
}

// imageStoreWarnings returns the WARN records of the image component, keyed
// by their code.
func imageStoreWarnings(t *testing.T, logs *bytes.Buffer) map[string]map[string]any {
	t.Helper()
	records := make(map[string]map[string]any)
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal("log line is not JSON", err)
		}
		if record["level"] != "WARN" || record["component"] != "images" {
			continue
		}
		code, _ := record["code"].(string)
		if _, seen := records[code]; seen {
			t.Errorf("warning %q logged twice", code)
		}
		records[code] = record
	}
	return records
}

// TestOpenImageStoreWarnsOverSoftLimitAndKeepsOriginals: startup reports the
// originals above the configured soft limit and the damaged originals it
// found, with fixed codes and numbers only, and deletes none of them (P0-1,
// G40.5).
func TestOpenImageStoreWarnsOverSoftLimitAndKeepsOriginals(t *testing.T) {
	base := imagesIntegrationScratch(t)
	media, root := filepath.Join(base, "media"), filepath.Join(base, "store")
	for _, directory := range []string{media, root} {
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	// Startup accounts names and sizes only, so sparse files stand in for
	// 80 MiB of originals; the empty one is damaged.
	var names, files []string
	for index, size := range []int64{40 << 20, 40 << 20, 0} {
		digest := sha256.Sum256([]byte{byte(index)})
		name := hex.EncodeToString(digest[:])
		if err := os.MkdirAll(filepath.Join(root, "originals", name[:2]), 0700); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(root, "originals", name[:2], name)
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if err := file.Truncate(size); err != nil {
			t.Fatal(err)
		}
		if err := file.Close(); err != nil {
			t.Fatal(err)
		}
		names, files = append(names, name), append(files, path)
	}
	c := config.DefaultImagesConfig()
	c.StoreRoot, c.StoreOriginalBytes = root, 64<<20
	var logs bytes.Buffer
	store, err := openImageStore(context.Background(), c, imageStoreRootsFake{media}, logging.New(&logs))
	if err != nil {
		t.Fatal("open image store", err)
	}
	t.Cleanup(func() { _ = store.Close(context.Background()) })
	warnings := imageStoreWarnings(t, &logs)
	over, damaged := warnings["image_store_originals_over_limit"], warnings["image_store_originals_damaged"]
	if over == nil || over["bytes"] != float64(80<<20) || over["total"] != float64(64<<20) {
		t.Errorf("no soft limit warning with the usage and the limit: %s", logs.String())
	}
	if damaged == nil || damaged["count"] != float64(1) {
		t.Errorf("no damaged originals warning with the count: %s", logs.String())
	}
	for _, secret := range append([]string{base, root, "originals" + string(filepath.Separator)}, names...) {
		if strings.Contains(logs.String(), secret) {
			t.Fatal("a startup warning names a path or a digest")
		}
	}
	for _, path := range files {
		if _, err := os.Stat(path); err != nil {
			t.Error("startup removed an original", err)
		}
	}
	if err := store.Close(context.Background()); err != nil {
		t.Fatal(err)
	}

	// Within the soft limit and without damage, startup says nothing.
	if err := os.Remove(files[1]); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(files[2]); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	store, err = openImageStore(context.Background(), c, imageStoreRootsFake{media}, logging.New(&logs))
	if err != nil {
		t.Fatal("reopen image store", err)
	}
	if warnings := imageStoreWarnings(t, &logs); len(warnings) != 0 {
		t.Errorf("warnings within the soft limit: %s", logs.String())
	}
}
