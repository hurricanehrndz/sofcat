package manifest

import (
	"errors"
	"log/slog"
	"os"

	"github.com/hurricanehrndz/sofcat/pkg/config"
	"github.com/hurricanehrndz/sofcat/pkg/download"
	"go.yaml.in/yaml/v4"
)

// Item represents a single object from the manifest
type Item struct {
	Name             string   `yaml:"name"`
	Includes         []string `yaml:"included_manifests"`
	Installs         []string `yaml:"managed_installs"`
	OptionalInstalls []string `yaml:"optional_installs"`
	DefaultInstalls  []string `yaml:"default_installs"`
	Uninstalls       []string `yaml:"managed_uninstalls"`
	Updates          []string `yaml:"managed_updates"`
	Catalogs         []string `yaml:"catalogs"`
	// FeaturedItems names the items the storefront shows first, in this
	// order. It offers nothing: a name counts only if the item is offered.
	FeaturedItems []string `yaml:"featured_items,omitempty"`
	// ConditionalItems is resolved by Expand; read the lists of its output.
	ConditionalItems []ConditionalItem `yaml:"conditional_items,omitempty"`
	// SelectedBy is the self-serve file's record of who selected each item:
	// item name to the caller's ID (a SID, or a uid in decimal). Only the
	// self-serve file has it.
	SelectedBy map[string]string `yaml:"selected_by,omitempty"`
	// PlacementSelections is the self-serve file's record of the placements a
	// user chose for a zip item: item name to its placements, sorted. An item
	// without an entry goes to every placement. It narrows only an item in
	// the self-serve managed_installs that no admin manifest requires. Only
	// the self-serve file has it.
	PlacementSelections map[string][]string `yaml:"placement_selections,omitempty"`
}

// This abstraction allows us to override when testing
var downloadGet = download.Get

// Get returns:
// 1) All manifest objects
// 2) Aditional catalogs that need to be added to the config
// 3) Any retrieval or parse error encountered while loading manifests
func Get(cfg config.Configuration) (manifests []Item, newCatalogs []string, err error) { //nolint:gocognit // CEILING: known-complex, split in Workstream B (kernel-repair)
	// Create a slice with the names of all manifests
	// This is so we can track them before we get the data
	var manifestsList []string

	// Setup iteration tracking for manifests
	var manifestsTotal int
	manifestsProcessed := 0
	manifestsRemaining := 1

	// Add the top level manifest to the list
	manifestsList = append(manifestsList, cfg.Manifest)

	for manifestsRemaining > 0 {
		currentManifest := manifestsList[manifestsProcessed]

		// Add the current manifest to our working list
		workingList := []string{currentManifest}

		// Download the manifest
		manifestURL := cfg.URL + "manifests/" + currentManifest + ".yaml"
		slog.Info("Manifest Url", "url", manifestURL)
		yamlFile, err := downloadGet(manifestURL)
		if err != nil {
			return nil, nil, err
		}

		newManifest, err := parseManifest(yamlFile)
		if err != nil {
			return nil, nil, err
		}

		// Add any includes to our working list
		workingList = append(workingList, newManifest.Includes...)

		// Get workingList unique items, and add to the real list
		for _, item := range workingList {

			// Check if unique in manifestsList
			uniqueInList := true
			for i := range manifestsList {
				if manifestsList[i] == item {
					uniqueInList = false
				}
			}
			// Update manifestsList if it is unique
			if uniqueInList {
				manifestsList = append(manifestsList, item)
			}
		}

		// Check if this is unique in manifests
		uniqueInManifests := true
		for i := range manifests {
			if manifests[i].Name == newManifest.Name {
				uniqueInManifests = false
			}
		}
		// Update manifests
		if uniqueInManifests {
			// manifests = append([]Item{newManifest}, manifests...)
			manifests = append(manifests, newManifest)
		}

		// If any catalogs are in the manifest, append them to the end of the list
		for _, newCatalog := range newManifest.Catalogs {
			// Before adding it, check if it is already on the list
			var match bool
			for _, oldCatalog := range cfg.Catalogs {
				if oldCatalog == newCatalog {
					match = true
				}
			}
			// If "match" is still false, it is not already in the catalog slice
			if !match {
				newCatalogs = append(newCatalogs, newCatalog)
			}
		}

		// Increment counters
		manifestsTotal = len(manifestsList)
		manifestsProcessed++
		manifestsRemaining = manifestsTotal - manifestsProcessed
	}

	// Add the local manifest after processing all other manifests
	if len(cfg.LocalManifests) > 0 {
		for _, manifest := range cfg.LocalManifests {
			var localManifest Item
			slog.Info("Manifest File", "path", manifest)
			localManifestsYaml, err := os.ReadFile(manifest)
			if err != nil {
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				return nil, nil, err
			}
			localManifest, err = parseManifest(localManifestsYaml)
			if err != nil {
				return nil, nil, err
			}
			manifests = append(manifests, localManifest)
		}
	}

	return manifests, newCatalogs, nil
}

func parseManifest(yamlFile []byte) (Item, error) {
	// Parse the new manifest
	var newManifest Item
	err := yaml.Unmarshal(yamlFile, &newManifest)
	if err != nil {
		return Item{}, err
	}
	return newManifest, nil
}
