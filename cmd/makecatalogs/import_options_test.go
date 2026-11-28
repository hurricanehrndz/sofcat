package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hurricanehrndz/sofcat/pkg/admin"
	"github.com/hurricanehrndz/sofcat/pkg/catalog"
)

func writeExe(t *testing.T) string {
	t.Helper()
	src := filepath.Join(t.TempDir(), "setup.exe")
	if err := os.WriteFile(src, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	return src
}

func runImportArgs(repo, src string, args ...string) (int, string) {
	var stdout, stderr bytes.Buffer
	code := run(append([]string{"import", repo, src}, args...), &stdout, &stderr)
	return code, stderr.String()
}

func writeImportYAML(t *testing.T, repo, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(repo, "import.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func fileExists(repo, rel string) bool {
	_, err := os.Stat(filepath.Join(repo, filepath.FromSlash(rel)))
	return err == nil
}

// The templates, from flags or from import.yaml, place the item and the
// installer; {catalog} makes the item directory.
func TestImportTemplates(t *testing.T) {
	const item, inst = "packages-info/{catalog}/{name}.yaml", "packages/{name}/{name}-{version}{ext}"
	for _, tc := range []struct {
		name string
		file string
		args []string
	}{
		{"flags", "", []string{"--item-path", item, "--installer-path", inst}},
		{"file", "item_path: " + item + "\ninstaller_path: " + inst + "\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			if tc.file != "" {
				writeImportYAML(t, repo, tc.file)
			}
			args := append([]string{"--name", "tool", "--version", "1.0", "--catalog", "testing"}, tc.args...)
			if code, stderr := runImportArgs(repo, writeExe(t), args...); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			if !fileExists(repo, "packages-info/testing/tool.yaml") || !fileExists(repo, "packages/tool/tool-1.0.exe") {
				t.Errorf("wrote %v", snapshot(t, repo))
			}
			data, _ := os.ReadFile(filepath.Join(repo, "packages-info", "testing", "tool.yaml"))
			if !strings.Contains(string(data), "location: packages/tool/tool-1.0.exe\n") {
				t.Errorf("item = %s", data)
			}
		})
	}
}

// A flag beats import.yaml, which beats the defaults.
func TestImportConfigPrecedence(t *testing.T) {
	src := writeExe(t)
	base := []string{"--name", "tool", "--version", "1.0"}

	repo := t.TempDir()
	writeImportYAML(t, repo, "item_path: packages-info/file/{name}.yaml\n")
	if code, stderr := runImportArgs(repo, src, append(base, "--item-path", "packages-info/flag/{name}.yaml")...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !fileExists(repo, "packages-info/flag/tool.yaml") || fileExists(repo, "packages-info/file/tool.yaml") {
		t.Errorf("flag did not win: %v", snapshot(t, repo))
	}

	repo = t.TempDir()
	writeImportYAML(t, repo, "item_path: packages-info/file/{name}.yaml\n")
	if code, stderr := runImportArgs(repo, src, base...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	// The file sets the item path only, so the installer keeps its default.
	if !fileExists(repo, "packages-info/file/tool.yaml") || !fileExists(repo, "packages/apps/tool/setup.exe") {
		t.Errorf("file did not apply: %v", snapshot(t, repo))
	}

	// A command-line location prefix beats the file's installer_path.
	repo = t.TempDir()
	writeImportYAML(t, repo, "installer_path: packages/file/{name}{ext}\n")
	if code, stderr := runImportArgs(repo, src, append(base, "--location-prefix", "packages/pfx")...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if !fileExists(repo, "packages/pfx/tool/setup.exe") {
		t.Errorf("prefix did not win: %v", snapshot(t, repo))
	}
}

// A template that cannot be rendered safely refuses, with nothing written.
func TestImportTemplateRefusalsWriteNothing(t *testing.T) {
	src := writeExe(t)
	for _, tc := range []struct {
		name string
		file string
		args []string
		want string
	}{
		{"unknown placeholder", "", []string{"--name", "tool", "--version", "1.0", "--installer-path", "packages/{nme}/x{ext}"}, "placeholder"},
		{"space in name", "", []string{"--name", "My Tool", "--version", "1.0", "--installer-path", "packages/{name}/x{ext}"}, "letters, digits"},
		{"bad version", "", []string{"--name", "tool", "--version", "1:0", "--item-path", "packages-info/{name}.yaml"}, "version"},
		{"escaping path", "", []string{"--name", "tool", "--version", "1.0", "--installer-path", "../{name}{ext}"}, "segment"},
		{"reserved segment", "", []string{"--name", "tool", "--version", "1.0", "--installer-path", "packages/CON/x{ext}"}, "reserved"},
		{"item outside packages-info", "", []string{"--name", "tool", "--version", "1.0", "--item-path", "items/{name}.yaml"}, "packages-info"},
		{"item not yaml", "", []string{"--name", "tool", "--version", "1.0", "--item-path", "packages-info/{name}.txt"}, ".yaml"},
		{"path and prefix", "", []string{"--name", "tool", "--version", "1.0", "--installer-path", "p/{name}{ext}", "--location-prefix", "p"}, "--location-prefix"},
		{"unknown key", "item_pth: x\n", []string{"--name", "tool", "--version", "1.0"}, "item_pth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			if tc.file != "" {
				writeImportYAML(t, repo, tc.file)
			}
			before := snapshot(t, repo)
			code, stderr := runImportArgs(repo, src, tc.args...)
			if code != 1 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit %d, stderr %q, want 1 and %q", code, stderr, tc.want)
			}
			if fmt.Sprint(snapshot(t, repo)) != fmt.Sprint(before) {
				t.Errorf("wrote %v", snapshot(t, repo))
			}
		})
	}
}

// Items are written with identity first and check, installer and uninstaller
// last, whatever order catalog.Item declares, and sequences aligned with
// their key.
func TestImportItemKeyOrder(t *testing.T) {
	repo := t.TempDir()
	src := filepath.Join(t.TempDir(), "hello.msi")
	if err := os.WriteFile(src, []byte("msi bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"--name", "hello", "--version", "1.2.0", "--display-name", "Hello"}
	if code, stderr := runImportArgs(repo, src, args...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("msi bytes")))
	want := `item_name: hello
catalog: testing
version: 1.2.0
display_name: Hello
installer:
  type: msi
  location: packages/apps/hello/hello.msi
  hash: ` + hash + `
uninstaller:
  type: msi
  location: packages/apps/hello/hello.msi
  hash: ` + hash + `
`
	got, _ := os.ReadFile(filepath.Join(repo, "packages-info", "hello.yaml"))
	if string(got) != want {
		t.Errorf("item =\n%s\nwant\n%s", got, want)
	}
}

// encodeItem moves check, installer and uninstaller behind the fragment
// keys, which catalog.Item declares in a different order.
func TestEncodeItemOrder(t *testing.T) {
	var info admin.PackageInfo
	info.ItemName, info.Catalog = "hello", "testing"
	info.Item.Version = "1.2.0"
	info.Item.DisplayName = "Hello"
	info.Item.Check.Registry = catalog.RegCheck{Name: "Hello", Version: "1.2.0"}
	info.Item.Installer = catalog.InstallerItem{Type: "msi", Location: "a.msi", Hash: "h", Arguments: []string{"ALLUSERS=1"}}
	info.Item.Uninstaller = catalog.InstallerItem{Type: "msi", Location: "a.msi", Hash: "h"}
	got, err := encodeItem(info)
	if err != nil {
		t.Fatal(err)
	}
	want := `item_name: hello
catalog: testing
version: 1.2.0
display_name: Hello
check:
  registry:
    name: Hello
    version: 1.2.0
installer:
  type: msi
  location: a.msi
  hash: h
  arguments:
  - ALLUSERS=1
uninstaller:
  type: msi
  location: a.msi
  hash: h
`
	if string(got) != want {
		t.Errorf("item =\n%s\nwant\n%s", got, want)
	}
}
