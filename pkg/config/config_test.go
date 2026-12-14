package config

import (
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/hurricanehrndz/sofcat/pkg/identity"
)

// TestGet tests that the configuration is retrieved and parsed properly
func TestGet(t *testing.T) {
	// Define what we expect in a successful test
	expected := Configuration{
		URL:             "https://example.com/sofcat/",
		URLPackages:     "https://example.com/sofcat/",
		Manifest:        "example_manifest",
		LocalManifests:  []string{"example_local_manifest"},
		Catalogs:        []string{"example_catalog"},
		AppDataPath:     filepath.Clean("c:/cpe/sofcat/"),
		Verbose:         true,
		Debug:           true,
		CheckOnly:       true,
		AuthUser:        "johnny",
		AuthPass:        "pizza",
		CachePath:       filepath.Clean("c:/cpe/sofcat/cache"),
		NupkgPath:       filepath.Clean("c:/cpe/sofcat/nupkg"),
		ServiceMode:     false,
		ServiceCommand:  "",
		ServiceInstall:  false,
		ServiceRemove:   false,
		ServiceStart:    false,
		ServiceStop:     false,
		ServiceStatus:   false,
		ServiceName:     "sofcat",
		ServiceInterval: "1h",
		ServicePipeName: "sofcat-service",
		Branding: Branding{
			Title:           "Acme Software Center",
			Tagline:         "Need help? Call the service desk at ext. 1234.",
			Logo:            `C:\ProgramData\SofCat\branding\logo.png`,
			BackgroundImage: `C:\ProgramData\SofCat\branding\banner.jpg`,
			BackgroundText:  "dark",
			LinkURL:         "https://example.com/help",
			LinkLabel:       "Get help",
			LinkPlacement:   "app_bar",
			LinkPosition:    "top_right",
			Accent:          "#0b6e4f",

			ListHeading:          "Software for your team",
			AppliesToFilterLabel: "Works with",
			TitleSize:            "large",
			TaglineSize:          "x-large",
			ContentWidth:         "full",
			FilterPlacement:      "left",
			NavPlacement:         "left",
			CategoryFilter:       "list",
			AppBarBrand:          "mark",
			BannerStyle:          "logo",
			BannerAlign:          "center",
			BannerHeight:         "x-large",
			Progress:             "button",
			ItemView:             "dialog",
			Scrollbar:            "slim",
			Home:                 "shelves",
			RefreshInterval:      "30m",
		},
		ConfigPath: "testdata/test_config.yaml",
	}

	// Save the original arguments
	origArgs := os.Args
	defer func() { os.Args = origArgs }()

	// Override with our input
	os.Args = []string{"sofcat.exe", "-config", "testdata/test_config.yaml"}

	// Run the actual code
	cfg := Get()

	// Compare the result with our expectations
	structsMatch := reflect.DeepEqual(expected, cfg)

	if !structsMatch {
		t.Errorf("\n\nExpected:\n\n%#v\n\nReceived:\n\n%#v", expected, cfg)
	}
}

// TestGetIgnoresLegacyRepoPath proves configs written for the removed -build
// mode, which still carry repo_path, keep loading for the agent.
func TestGetIgnoresLegacyRepoPath(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "legacy_config.yaml")
	configYAML := []byte(`
url: https://example.com/sofcat/
manifest: example_manifest
app_data_path: c:/cpe/sofcat/
repo_path: c:/repo/sofcat
`)
	if err := os.WriteFile(configPath, configYAML, 0o644); err != nil {
		t.Fatal(err)
	}

	origArgs := os.Args
	defer func() { os.Args = origArgs }()
	origExit := osExit
	defer func() { osExit = origExit }()
	osExit = func(code int) { t.Fatalf("unexpected exit %d", code) }

	os.Args = []string{"sofcat.exe", "--config", configPath}
	cfg := Get()

	if cfg.Manifest != "example_manifest" || cfg.URL != "https://example.com/sofcat/" {
		t.Fatalf("legacy config not parsed: %#v", cfg)
	}
}

// TestGetRequiresManifestAndURL covers the normal-run validation. It used to
// sit behind a build/import exemption; now every non-service run needs both.
func TestGetRequiresManifestAndURL(t *testing.T) {
	tests := map[string]string{
		"no manifest": "url: https://example.com/sofcat/\n",
		"no url":      "manifest: example_manifest\n",
	}
	for name, configYAML := range tests {
		t.Run(name, func(t *testing.T) {
			configPath := filepath.Join(t.TempDir(), "config.yaml")
			if err := os.WriteFile(configPath, []byte(configYAML), 0o644); err != nil {
				t.Fatal(err)
			}

			origArgs := os.Args
			defer func() { os.Args = origArgs }()
			origExit := osExit
			defer func() { osExit = origExit }()

			// osExit must stop Get, as os.Exit would, so unwind with a panic.
			type exitCode int
			osExit = func(code int) { panic(exitCode(code)) }

			os.Args = []string{"sofcat.exe", "--config", configPath}
			code := func() (code exitCode) {
				defer func() {
					if r := recover(); r != nil {
						code = r.(exitCode)
					}
				}()
				Get()
				return 0
			}()
			if code != 1 {
				t.Fatalf("expected exit 1, got %d", code)
			}
		})
	}
}

// TestParseArguments tests if flag is parsed correctly
func TestParseArguments(t *testing.T) {
	// Set our expectations
	expectedConfig := `.\fake.yaml`
	expectedVerbose := true
	expectedDebug := true
	expectedCheckOnly := true

	// Save the original arguments
	origArgs := os.Args
	defer func() { os.Args = origArgs }()

	// Override with our input
	os.Args = []string{"sofcat.exe", "--verbose", "--debug", "--checkonly", "--config", `.\fake.yaml`}

	// Run code
	configArg, verboseArg, debugArg, checkonlyArg := parseArguments()

	// Compare config
	if have, want := configArg, expectedConfig; have != want {
		t.Errorf("have %s, want %s", have, want)
	}

	// Compare checkonly
	if have, want := checkonlyArg, expectedCheckOnly; have != want {
		t.Errorf("have %v, want %v", have, want)
	}

	// Compare verbose
	if have, want := verboseArg, expectedVerbose; have != want {
		t.Errorf("have %v, want %v", have, want)
	}

	// Compare debug
	if have, want := debugArg, expectedDebug; have != want {
		t.Errorf("have %v, want %v", have, want)
	}
}

// Example tests if help is is parsed properly
func Example() {
	// Save the original osExit
	origExit := osExit
	defer func() { osExit = origExit }()

	// Override with a fake exit
	// var exitCode int
	osExit = func(code int) {
		_ = code
	}

	// Save the original arguments
	origArgs := os.Args
	defer func() { os.Args = origArgs }()

	// Override with our input
	os.Args = []string{"sofcat.exe", "--help"}

	// Run code, ignoring the return values
	_, _, _, _ = parseArguments()

	// Output:
	// unknown unknown
	//
	// SofCat - Munki-like Application Management for Windows
	// https://github.com/hurricanehrndz/sofcat
	//
	// Usage: sofcat.exe [options]
	//
	// Options:
	// -c, -config         path to configuration file in yaml format
	// -C, -checkonly	    enable check only mode
	// -v, -verbose        enable verbose output
	// -d, -debug          enable debug output
	// -a, -about          displays the version number and other build info
	// -V, -version        display the version number
	// -s, -service        run SofCat as a service (Windows SCM or macOS launchd)
	// -S, -servicecmd     send a command to a running SofCat service (run|GetServiceInfo|ListOptionalInstalls|GetBranding|GetItemIcon:iconName|InstallItem:itemName[:placement]|RemoveItem:itemName[:placement]|StreamOperationStatus:operationId|CancelOperation:operationId|ListUserPlacements|ReportUserPlacements:item,placement,outcome[,error])
	// -serviceinstall     install and start the SofCat service, restrict its data directory to SYSTEM and Administrators (root on macOS) and register the per-user helper at logon (Windows)
	// -serviceremove      stop and remove the SofCat service and the helper's logon entry, and end running helpers and storefronts (Windows)
	// -servicestart       start the SofCat service
	// -servicestop        stop the SofCat service
	// -servicestatus      show the SofCat service status
	// -h, -help           display this help message
}

// TestGetServiceModeToleratesMissingConfig: the installer runs -serviceinstall
// and starts the service before management tooling has written config.yaml,
// so -service and the service-control flags must come up with defaults
// instead of exiting, and a service restart then picks the file up.
func TestGetServiceModeToleratesMissingConfig(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")

	origArgs := os.Args
	defer func() { os.Args = origArgs }()
	origExit := osExit
	defer func() { osExit = origExit }()
	osExit = func(code int) { t.Fatalf("unexpected exit %d", code) }

	for _, flagName := range []string{"-service", "-serviceinstall", "-serviceremove"} {
		resetServiceFlags()
		os.Args = []string{"sofcat.exe", "--config", configPath, flagName}
		cfg := Get()
		if cfg.ServiceName != "sofcat" || cfg.ServicePipeName != "sofcat-service" || cfg.ConfigPath != configPath {
			t.Fatalf("%s: service defaults not applied: %+v", flagName, cfg)
		}
		if cfg.URL != "" || cfg.Manifest != "" {
			t.Fatalf("%s: expected an empty configuration, got %+v", flagName, cfg)
		}
		if flagName == "-service" && !cfg.ServiceMode {
			t.Fatalf("-service without a config file did not enter service mode: %+v", cfg)
		}
	}
	if !serviceRemoveArg {
		t.Fatal("-serviceremove not parsed")
	}
}

// resetServiceFlags clears the bool flags Get leaves set, so one test can
// parse several command lines; flag.Parse never resets a value.
func resetServiceFlags() {
	serviceArg, serviceInstallArg, serviceRemoveArg = false, false, false
}

// A rebranded build must default to its own service, pipe and data directory,
// or it collides with a stock install on the same machine.
func TestGetDefaultsFollowIdentity(t *testing.T) {
	origSlug, origName := identity.Slug, identity.Name
	defer func() { identity.Slug, identity.Name = origSlug, origName }()
	identity.Slug, identity.Name = "acme", "Acme Software Center"

	origArgs := os.Args
	defer func() { os.Args = origArgs }()
	origExit := osExit
	defer func() { osExit = origExit }()
	osExit = func(code int) { t.Fatalf("unexpected exit %d", code) }

	os.Args = []string{"acme.exe", "--config", filepath.Join(t.TempDir(), "config.yaml"), "-service"}
	cfg := Get()
	if cfg.ServiceName != "acme" || cfg.ServicePipeName != "acme-service" || cfg.AppDataPath != identity.DataDir() {
		t.Fatalf("defaults ignore identity: %+v", cfg)
	}
}

// A rebranded build's -h must name the brand and its own binary, not SofCat.
func TestHelpFollowsIdentity(t *testing.T) {
	origName := identity.Name
	defer func() { identity.Name = origName }()
	identity.Name = "Acme Software Center"

	origArgs, origStdout, origExit := os.Args, os.Stdout, osExit
	defer func() { os.Args, os.Stdout, osExit, helpArg = origArgs, origStdout, origExit, false }()
	osExit = func(int) {}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w

	os.Args = []string{"acme.exe", "-h"}
	_, _, _, _ = parseArguments()
	_ = w.Close()
	out, _ := io.ReadAll(r)

	help := string(out)
	for _, want := range []string{"Acme Software Center - ", "Usage: acme.exe [options]", "start the Acme Software Center service"} {
		if !strings.Contains(help, want) {
			t.Errorf("help lacks %q:\n%s", want, help)
		}
	}
	if strings.Contains(help, "SofCat") {
		t.Errorf("help still names SofCat:\n%s", help)
	}
}
