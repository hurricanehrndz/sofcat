package manifest

import (
	"reflect"
	"testing"

	"github.com/hurricanehrndz/sofcat/pkg/conditions"
	yaml "go.yaml.in/yaml/v4"
)

const conditionalManifest = `
name: site
managed_installs: [Base]
conditional_items:
  - condition: os == "windows"
    managed_installs: [WinTool]
    managed_uninstalls: [OldWinTool]
    conditional_items:
      - condition: arch == "arm64"
        managed_installs: [ArmTool]
      - condition: arch == "amd64"
        optional_installs: [X64Optional]
  - condition: os == "darwin"
    managed_installs: [MacTool]
    conditional_items:
      - condition: arch == "amd64"
        managed_installs: [IntelMacTool]
  - condition: '"lab" in machine_groups'
    managed_installs: [LabTool]
    optional_installs: [LabOptional]
    default_installs: [LabDefault]
    managed_uninstalls: [LabRemoved]
    managed_updates: [LabUpdate]
    conditional_items:
      - condition: os == "windows"
        managed_installs: [LabWinTool]
  - condition: arch ==
    managed_installs: [Broken]
`

func TestExpand(t *testing.T) {
	var m Item
	if err := yaml.Unmarshal([]byte(conditionalManifest), &m); err != nil {
		t.Fatal(err)
	}
	effective, held := Expand([]Item{m}, conditions.Facts{"os": "windows", "arch": "amd64"})

	// Inner true under outer true contributes; anything under outer false
	// contributes nothing; a syntax error contributes nothing; an unknown
	// block's items are in no effective list, removals included.
	want := Item{
		Name:             "site",
		Installs:         []string{"Base", "WinTool"},
		OptionalInstalls: []string{"X64Optional"},
		Uninstalls:       []string{"OldWinTool"},
	}
	if len(effective) != 1 || !reflect.DeepEqual(effective[0], want) {
		t.Errorf("effective = %+v\nwant        %+v", effective, want)
	}
	// The unknown block holds every name under it, nested blocks included.
	wantHeld := []Held{{
		Condition: `"lab" in machine_groups`,
		Missing:   []string{"machine_groups"},
		Items:     []string{"LabTool", "LabOptional", "LabDefault", "LabRemoved", "LabUpdate", "LabWinTool"},
	}}
	if !reflect.DeepEqual(held, wantHeld) {
		t.Errorf("held = %+v\nwant   %+v", held, wantHeld)
	}
	// The caller's manifests are left alone.
	if len(m.Installs) != 1 || len(m.ConditionalItems) != 4 {
		t.Errorf("Expand changed its input: %+v", m)
	}
}

// featured_items merges like the other lists: a true block appends its list
// to the manifest's, top level first, in block order. It installs and removes
// nothing, so a name only featured under an unknown block is not held.
func TestExpandFeaturedItems(t *testing.T) {
	facts := conditions.Facts{"os": "windows", "arch": "amd64"}
	tests := []struct {
		name         string
		manifest     string
		wantFeatured []string
		wantHeld     []Held
	}{
		{
			name: "top level",
			manifest: `
name: site
featured_items: [Slack, VLC]
`,
			wantFeatured: []string{"Slack", "VLC"},
		},
		{
			name: "true block appends after the top level",
			manifest: `
name: site
featured_items: [Slack]
conditional_items:
  - condition: os == "windows"
    featured_items: [WinTool, Slack]
`,
			wantFeatured: []string{"Slack", "WinTool", "Slack"},
		},
		{
			name: "false and broken blocks add nothing",
			manifest: `
name: site
featured_items: [Slack]
conditional_items:
  - condition: os == "darwin"
    featured_items: [MacTool]
    conditional_items:
      - condition: arch == "amd64"
        featured_items: [IntelMacTool]
  - condition: arch ==
    featured_items: [Broken]
`,
			wantFeatured: []string{"Slack"},
		},
		{
			name: "nested blocks in Expand order",
			manifest: `
name: site
conditional_items:
  - condition: os == "windows"
    featured_items: [Outer]
    conditional_items:
      - condition: arch == "amd64"
        featured_items: [Inner]
      - condition: arch == "arm64"
        featured_items: [ArmOnly]
  - condition: arch == "amd64"
    featured_items: [Later]
`,
			wantFeatured: []string{"Outer", "Inner", "Later"},
		},
		{
			name: "unknown block features nothing and holds only what it lists elsewhere",
			manifest: `
name: site
featured_items: [Slack]
conditional_items:
  - condition: '"lab" in machine_groups'
    optional_installs: [CUDA]
    featured_items: [CUDA, Slack]
    conditional_items:
      - condition: os == "windows"
        featured_items: [LabFeatured]
`,
			wantFeatured: []string{"Slack"},
			wantHeld:     []Held{{Condition: `"lab" in machine_groups`, Missing: []string{"machine_groups"}, Items: []string{"CUDA"}}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m Item
			if err := yaml.Unmarshal([]byte(tt.manifest), &m); err != nil {
				t.Fatal(err)
			}
			effective, held := Expand([]Item{m}, facts)
			if len(effective) != 1 || !reflect.DeepEqual(effective[0].FeaturedItems, tt.wantFeatured) {
				t.Errorf("featured = %v, want %v", effective[0].FeaturedItems, tt.wantFeatured)
			}
			if !reflect.DeepEqual(held, tt.wantHeld) {
				t.Errorf("held = %+v\nwant   %+v", held, tt.wantHeld)
			}
		})
	}
}

// Appending a block's featured_items must not write into the caller's list.
func TestExpandFeaturedItemsLeavesInputAlone(t *testing.T) {
	top := make([]string, 1, 4)
	top[0] = "Slack"
	m := Item{Name: "site", FeaturedItems: top, ConditionalItems: []ConditionalItem{{Condition: `os == "windows"`, FeaturedItems: []string{"WinTool"}}}}
	effective, _ := Expand([]Item{m, m}, conditions.Facts{"os": "windows"})
	for i, e := range effective {
		if !reflect.DeepEqual(e.FeaturedItems, []string{"Slack", "WinTool"}) {
			t.Errorf("effective[%d].FeaturedItems = %v", i, e.FeaturedItems)
		}
	}
	if got := top[:cap(top)]; got[1] != "" {
		t.Errorf("Expand wrote into the caller's backing array: %v", got)
	}
}
