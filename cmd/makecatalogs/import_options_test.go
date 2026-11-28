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

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// The content options fill the item; a fragment beats a nuspec and an
// option beats the fragment.
func TestImportItemContent(t *testing.T) {
	repo := t.TempDir()
	src := writeNupkg(t, t.TempDir(), "hello", "1.2.0")
	frag := writeTemp(t, "frag.yaml", "display_name: Fragment Name\ndescription: From fragment\ndependencies: [base]\nblocking_apps: [hello.exe]\nrestart_action: RequireRestart\n")
	check := writeTemp(t, "check.yaml", "registry:\n  name: Hello\n  version: 1.2.0\n")
	uninst := writeTemp(t, "uninst.json", `{"type": "exe", "location": "packages/x/u.exe", "hash": "abc"}`)
	code, stderr := runImportArgs(repo, src, "--item", frag, "--check", check, "--uninstaller", uninst,
		"--display-name", "Flag Name", "--argument", "/S", "--argument", "ALLUSERS=1", "--success-code", "3010", "--success-code", "1641")
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	it := readInfo(t, repo, "hello").Item
	if it.DisplayName != "Flag Name" || it.Description != "From fragment" || it.Developer != "Example Corp" ||
		fmt.Sprint(it.Dependencies, it.BlockingApps) != "[base] [hello.exe]" || it.RestartAction != "RequireRestart" {
		t.Errorf("item = %+v", it)
	}
	if it.Check.Registry.Name != "Hello" || it.Check.Registry.Version != "1.2.0" {
		t.Errorf("check = %+v", it.Check)
	}
	if fmt.Sprint(it.Installer.Arguments, it.Installer.SuccessCodes) != "[/S ALLUSERS=1] [3010 1641]" {
		t.Errorf("installer = %+v", it.Installer)
	}
	if it.Uninstaller.Type != "exe" || it.Uninstaller.Location != "packages/x/u.exe" {
		t.Errorf("uninstaller = %+v", it.Uninstaller)
	}
}

// An uninstaller script is copied under its template, hashed and referenced
// as a ps1 uninstaller; import.yaml may move it.
func TestImportUninstallerScript(t *testing.T) {
	script := writeTemp(t, "remove.ps1", "Remove-Thing\n")
	base := []string{"--name", "tool", "--version", "1.0", "--uninstaller-script", script}
	for _, tc := range []struct{ file, want string }{
		{"", "packages/tool/tool-1.0-uninstall.ps1"},
		{"uninstaller_script_path: scripts/{name}/{basename}\n", "scripts/tool/remove.ps1"},
	} {
		repo := t.TempDir()
		if tc.file != "" {
			writeImportYAML(t, repo, tc.file)
		}
		if code, stderr := runImportArgs(repo, writeExe(t), base...); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr)
		}
		un := readInfo(t, repo, "tool").Item.Uninstaller
		if un.Type != "ps1" || un.Location != tc.want || un.Hash != sha("Remove-Thing\n") || !fileExists(repo, tc.want) {
			t.Errorf("uninstaller = %+v, snapshot %v", un, snapshot(t, repo))
		}
	}
}

// Content options that cannot apply refuse with nothing written.
func TestImportContentRefusalsWriteNothing(t *testing.T) {
	badFrag := writeTemp(t, "bad.yaml", "display_name: X\nversion: 9.9\n")
	badCheck := writeTemp(t, "check.yaml", "chekc: {name: x}\n")
	script := writeTemp(t, "remove.ps1", "x")
	uninst := writeTemp(t, "u.yaml", "type: exe\n")
	base := []string{"--name", "tool", "--version", "1.0"}
	for _, tc := range []struct {
		name string
		args []string
		code int
		want string
	}{
		{"fragment key", []string{"--item", badFrag}, 1, `"version" cannot be set`},
		{"check typo", []string{"--check", badCheck}, 1, "chekc"},
		{"missing fragment", []string{"--item", filepath.Join(t.TempDir(), "none")}, 1, "no such file"},
		{"both uninstallers", []string{"--uninstaller", uninst, "--uninstaller-script", script}, 2, "cannot be combined"},
		{"bad success code", []string{"--success-code", "x"}, 2, "invalid value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			code, stderr := runImportArgs(repo, writeExe(t), append(base, tc.args...)...)
			if code != tc.code || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit %d, stderr %q, want %d and %q", code, stderr, tc.code, tc.want)
			}
			if got := snapshot(t, repo); len(got) != 0 {
				t.Errorf("wrote %v", got)
			}
		})
	}
}
