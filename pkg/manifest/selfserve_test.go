package manifest

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hurricanehrndz/sofcat/pkg/filelock"
)

func TestLoadSelfServeMissingFileReturnsNamedEmpty(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service-manifest.yaml")

	entry, err := LoadSelfServe(path)
	if err != nil {
		t.Fatalf("LoadSelfServe on missing file failed: %v", err)
	}
	if entry.Name != "service-manifest" {
		t.Fatalf("expected default name %q, got %q", "service-manifest", entry.Name)
	}
	if len(entry.Installs) != 0 {
		t.Fatalf("expected empty installs, got %#v", entry.Installs)
	}
}

func TestSaveSelfServePersistsAndDropsLists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service-manifest.yaml")

	saved := Item{
		Name:                "service-manifest",
		Installs:            []string{"GoogleChrome"},
		Uninstalls:          []string{"7zip"},
		DefaultInstalls:     []string{"DemoDefault"},
		SelectedBy:          map[string]string{"GoogleChrome": "S-1-5-21-1-2-3-1001"},
		PlacementSelections: map[string][]string{"GoogleChrome": {"claude"}},
		// These must be dropped on save.
		Includes:      []string{"other-manifest"},
		Catalogs:      []string{"prod"},
		Updates:       []string{"SomeUpdate"},
		FeaturedItems: []string{"GoogleChrome"},
	}
	if err := SaveSelfServe(path, saved); err != nil {
		t.Fatalf("SaveSelfServe failed: %v", err)
	}

	got, err := LoadSelfServe(path)
	if err != nil {
		t.Fatalf("LoadSelfServe failed: %v", err)
	}

	if !reflect.DeepEqual(got.Installs, []string{"GoogleChrome"}) {
		t.Fatalf("unexpected installs: %#v", got.Installs)
	}
	if !reflect.DeepEqual(got.Uninstalls, []string{"7zip"}) {
		t.Fatalf("expected Uninstalls persisted, got %#v", got.Uninstalls)
	}
	if !reflect.DeepEqual(got.DefaultInstalls, []string{"DemoDefault"}) {
		t.Fatalf("expected DefaultInstalls persisted, got %#v", got.DefaultInstalls)
	}
	// selected_by is the file's own record of who selected each item.
	if !reflect.DeepEqual(got.SelectedBy, saved.SelectedBy) {
		t.Fatalf("expected SelectedBy persisted, got %#v", got.SelectedBy)
	}
	if !reflect.DeepEqual(got.PlacementSelections, saved.PlacementSelections) {
		t.Fatalf("expected PlacementSelections persisted, got %#v", got.PlacementSelections)
	}
	// Save nils these lists; they marshal as `[]` and load back empty (not nil).
	if len(got.Includes) != 0 || len(got.Catalogs) != 0 || len(got.Updates) != 0 || len(got.FeaturedItems) != 0 {
		t.Fatalf("expected includes/catalogs/updates/featured_items dropped, got %#v", got)
	}
	// featured_items is the admin's; the self-serve file never even names it.
	if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "featured_items") {
		t.Fatalf("self-serve file holds featured_items (err %v):\n%s", err, data)
	}
}

// Concurrent updates must all land: a cancel reverts a selection while a run
// may be saving the same file.
func TestUpdateSelfServeKeepsConcurrentWrites(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service-manifest.yaml")
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := UpdateSelfServe(path, func(entry *Item) bool {
				entry.Installs = append(entry.Installs, fmt.Sprintf("item-%02d", i))
				return true
			})
			if err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	got, err := LoadSelfServe(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Installs) != 20 {
		t.Fatalf("kept %d of 20 concurrent writes: %v", len(got.Installs), got.Installs)
	}
}

// Another process's update (a command-line run beside the service) holds the
// file lock; an update here waits for it and then sees that process's write.
func TestUpdateSelfServeWaitsForOtherProcess(t *testing.T) {
	path := filepath.Join(t.TempDir(), "service-manifest.yaml")
	unlock, err := filelock.Lock(path + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- UpdateSelfServe(path, func(entry *Item) bool {
			entry.Installs = append(entry.Installs, "mine")
			return true
		})
	}()
	select {
	case early := <-done:
		t.Fatalf("update did not wait for the file lock: %v", early)
	case <-time.After(200 * time.Millisecond):
	}
	if err = SaveSelfServe(path, Item{Name: "self-serve", Installs: []string{"theirs"}}); err != nil {
		t.Fatal(err)
	}
	unlock()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	got, err := LoadSelfServe(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got.Installs, []string{"theirs", "mine"}) {
		t.Fatalf("Installs = %v, want the other process's write kept", got.Installs)
	}
}
