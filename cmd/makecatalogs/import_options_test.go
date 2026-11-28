package main

import (
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/json"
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

// runImportOut is runImportArgs with the output as well.
func runImportOut(repo, src string, args ...string) (code int, stdout, stderr string) {
	var out, errb bytes.Buffer
	code = run(append([]string{"import", repo, src}, args...), &out, &errb)
	return code, out.String(), errb.String()
}

func decodeResult(t *testing.T, stdout string) importResult {
	t.Helper()
	var res importResult
	if err := json.Unmarshal([]byte(stdout), &res); err != nil || strings.Count(stdout, "\n") != 1 {
		t.Fatalf("stdout is not one JSON object: %q (%v)", stdout, err)
	}
	return res
}

const layoutArgs = "--item-path=packages-info/{catalog}/{name}.yaml,--installer-path=packages/{name}/{name}-{version}{ext}"

func layout() []string { return strings.Split(layoutArgs, ",") }

// --json reports the paths written, item first, with location and hash;
// a refusal reports [] and exit 1.
func TestImportJSON(t *testing.T) {
	repo := t.TempDir()
	script := writeTemp(t, "remove.ps1", "x")
	args := append(layout(), "--name", "tool", "--version", "1.0", "--json", "--uninstaller-script", script)
	code, stdout, _ := runImportOut(repo, writeExe(t), args...)
	res := decodeResult(t, stdout)
	want := importResult{
		Status: "imported", Location: "packages/tool/tool-1.0.exe", SHA256: sha("MZ"),
		Paths: []string{"packages-info/testing/tool.yaml", "packages/tool/tool-1.0.exe", "packages/tool/tool-1.0-uninstall.ps1"},
	}
	if code != 0 || fmt.Sprint(res) != fmt.Sprint(want) {
		t.Errorf("exit %d, result %+v, want %+v", code, res, want)
	}

	code, stdout, stderr := runImportOut(repo, writeExe(t), args...)
	res = decodeResult(t, stdout)
	if code != 1 || res.Status != "refused" || !strings.Contains(res.Reason, "exists") || res.Paths == nil || len(res.Paths) != 0 {
		t.Errorf("exit %d, result %+v", code, res)
	}
	if !strings.Contains(stderr, "exists") || !strings.Contains(stdout, `"paths":[]`) {
		t.Errorf("stderr %q, stdout %q", stderr, stdout)
	}

	if code, _, _ = runImportOut(repo, writeExe(t), "--json", "--bogus"); code != 2 {
		t.Errorf("usage exit = %d, want 2", code)
	}
}

// --dry-run reports the same result and writes nothing.
func TestImportDryRun(t *testing.T) {
	repo := t.TempDir()
	args := append(layout(), "--name", "tool", "--version", "1.0", "--json")
	_, real, _ := runImportOut(t.TempDir(), writeExe(t), args...)
	code, stdout, _ := runImportOut(repo, writeExe(t), append(args, "--dry-run")...)
	if code != 0 || stdout != real {
		t.Errorf("exit %d, stdout %q, want %q", code, stdout, real)
	}
	if got := snapshot(t, repo); len(got) != 0 {
		t.Errorf("wrote %v", got)
	}
	// A dry run also refuses what the import would.
	runImportOut(repo, writeExe(t), args...)
	if code, _, _ = runImportOut(repo, writeExe(t), append(args, "--dry-run")...); code != 1 {
		t.Errorf("dry run over existing files: exit %d, want 1", code)
	}
}

// A failed validation undoes every write, byte for byte, whether the item
// is new or replaces one.
func TestImportValidateRollsBack(t *testing.T) {
	bad := writeTemp(t, "frag.yaml", "icon_name: missing.png\n")
	args := append(layout(), "--name", "tool", "--version", "1.0", "--validate", "--item", bad)

	repo := t.TempDir()
	before := snapshot(t, repo)
	code, _, stderr := runImportOut(repo, writeExe(t), args...)
	if code != 1 || !strings.Contains(stderr, "missing.png") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if after := snapshot(t, repo); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("new item: wrote %v", after)
	}

	old := "item_name: tool\ncatalog: testing\nversion: 0.9\n"
	if err := os.MkdirAll(filepath.Join(repo, "packages-info", "testing"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "packages-info", "testing", "tool.yaml"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	before = snapshot(t, repo)
	if code, _, stderr = runImportOut(repo, writeExe(t), append(args, "--force")...); code != 1 {
		t.Fatalf("forced: exit %d, stderr %q", code, stderr)
	}
	if after := snapshot(t, repo); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("replaced item: now %v, want %v", after, before)
	}

	// Without the bad icon the same import validates and keeps its files.
	good := append(layout(), "--name", "tool", "--version", "1.0", "--validate", "--force")
	if code, _, stderr = runImportOut(repo, writeExe(t), good...); code != 0 || !fileExists(repo, "packages/tool/tool-1.0.exe") {
		t.Errorf("exit %d, stderr %q, snapshot %v", code, stderr, snapshot(t, repo))
	}
}

// immutableRepo is a repo whose import.yaml sets the neutral layout with
// immutable installers.
func immutableRepo(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	writeImportYAML(t, repo, "item_path: packages-info/{catalog}/{name}.yaml\ninstaller_path: packages/{name}/{name}-{version}{ext}\nimmutable_installers: true\n")
	return repo
}

func writeMSI(t *testing.T, body string) string {
	t.Helper()
	return writeTemp(t, "hello-1.2.0-x86_64.msi", body)
}

var helloArgs = []string{"--name", "hello", "--version", "1.2.0", "--catalog", "testing", "--json"}

// The same installer imported twice is imported, then unchanged, and the
// second run writes nothing, --force or not.
func TestImportImmutableUnchanged(t *testing.T) {
	repo := immutableRepo(t)
	src := writeMSI(t, "msi bytes")
	code, stdout, stderr := runImportOut(repo, src, helloArgs...)
	if res := decodeResult(t, stdout); code != 0 || res.Status != "imported" || len(res.Paths) != 2 {
		t.Fatalf("first: exit %d, %+v, %s", code, res, stderr)
	}
	before := snapshot(t, repo)
	for _, extra := range [][]string{nil, {"--force"}, {"--dry-run"}} {
		code, stdout, _ = runImportOut(repo, src, append(helloArgs, extra...)...)
		res := decodeResult(t, stdout)
		if code != 3 || res.Status != "unchanged" || len(res.Paths) != 0 || res.Location != "packages/hello/hello-1.2.0.msi" || res.SHA256 != sha("msi bytes") {
			t.Errorf("%v: exit %d, %+v", extra, code, res)
		}
		if after := snapshot(t, repo); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%v: wrote %v", extra, after)
		}
	}
	// Plain text says so too, with the same exit code.
	if code, out, _ := runImportOut(repo, src, "--name", "hello", "--version", "1.2.0"); code != 3 || !strings.Contains(out, "Unchanged") {
		t.Errorf("text: exit %d, %q", code, out)
	}
}

// New bytes at an existing path are refused, with or without --force, and
// nothing changes; a path without {version} says why.
func TestImportImmutableRefusesNewBytes(t *testing.T) {
	repo := immutableRepo(t)
	if code, _, stderr := runImportOut(repo, writeMSI(t, "msi bytes"), helloArgs...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	before := snapshot(t, repo)
	changed := writeMSI(t, "other bytes")
	for _, extra := range [][]string{nil, {"--force"}} {
		code, stdout, stderr := runImportOut(repo, changed, append(helloArgs, extra...)...)
		res := decodeResult(t, stdout)
		if code != 1 || res.Status != "refused" || !strings.Contains(stderr, "other bytes") || len(res.Paths) != 0 {
			t.Errorf("%v: exit %d, %+v, %q", extra, code, res, stderr)
		}
		if after := snapshot(t, repo); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("%v: wrote %v", extra, after)
		}
	}

	repo = t.TempDir()
	writeImportYAML(t, repo, "immutable_installers: true\n")
	args := []string{"--name", "hello", "--version", "1.2.0"}
	runImportOut(repo, writeMSI(t, "msi bytes"), args...)
	if code, _, stderr := runImportOut(repo, changed, append(args, "--force")...); code != 1 || !strings.Contains(stderr, "no {version}") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
}

// A file already holding the bytes, or a git-fat stub of them, is reused:
// not copied, not in paths. --force then replaces the item file only.
func TestImportImmutableReuse(t *testing.T) {
	body := "msi bytes"
	stub := func(size int) string {
		return fmt.Sprintf("#$# git-fat %x %20d\n", sha1.Sum([]byte(body)), size)
	}
	for _, tc := range []struct {
		name, existing string
		ok             bool
	}{
		{"same bytes", body, true},
		{"matching stub", stub(len(body)), true},
		{"stub of another size", stub(len(body) + 1), false},
		{"stub of other bytes", "#$# git-fat " + strings.Repeat("0", 40) + " " + fmt.Sprintf("%20d\n", len(body)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := immutableRepo(t)
			dest := filepath.Join(repo, "packages", "hello", "hello-1.2.0.msi")
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dest, []byte(tc.existing), 0o644); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := runImportOut(repo, writeMSI(t, body), helloArgs...)
			res := decodeResult(t, stdout)
			got, _ := os.ReadFile(dest)
			if string(got) != tc.existing {
				t.Errorf("installer rewritten: %q", got)
			}
			if tc.ok != (code == 0) {
				t.Fatalf("exit %d, %+v, %s", code, res, stderr)
			}
			if tc.ok && fmt.Sprint(res.Paths) != "[packages-info/testing/hello.yaml]" {
				t.Errorf("paths = %v", res.Paths)
			}
		})
	}

	// An item file that exists is replaced with --force, though the
	// installer is reused.
	repo := immutableRepo(t)
	src := writeMSI(t, body)
	runImportOut(repo, src, helloArgs...)
	item := filepath.Join(repo, "packages-info", "testing", "hello.yaml")
	if err := os.WriteFile(item, []byte("item_name: hello\ncatalog: testing\nversion: 0.1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, stdout, _ := runImportOut(repo, src, append(helloArgs, "--force")...)
	if res := decodeResult(t, stdout); code != 0 || fmt.Sprint(res.Paths) != "[packages-info/testing/hello.yaml]" {
		t.Errorf("exit %d, %+v", code, res)
	}
}

// The uninstaller script is immutable too.
func TestImportImmutableScript(t *testing.T) {
	repo := immutableRepo(t)
	args := []string{"--version", "1.0", "--uninstaller-script-path", "scripts/uninstall.ps1"}
	if code, _, stderr := runImportOut(repo, writeExe(t), append(args, "--name", "tool", "--uninstaller-script", writeTemp(t, "u.ps1", "one"))...); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	before := snapshot(t, repo)
	other := writeTemp(t, "u.ps1", "two")
	// Another item with its own installer path, but the same script path.
	code, _, stderr := runImportOut(repo, writeExe(t), append(args, "--force", "--name", "tool2", "--uninstaller-script", other)...)

	if code != 1 || !strings.Contains(stderr, "uninstall.ps1") {
		t.Errorf("exit %d, stderr %q", code, stderr)
	}
	if after := snapshot(t, repo); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("wrote %v", after)
	}
}

// The msi fixtures in testdata were built with embala 0.15.0 from a one-file
// package (hello.txt), by `embala build --config embala.toml --formats msi`.
// embala.toml names the package hello (display-name "Hello"; hello-year has
// display-name "Hello 2024"), version 1.2.0, arch x86_64 and sets only
// [package] and [msi] main-executable and files.

func TestMSIProperties(t *testing.T) {
	for file, name := range map[string]string{
		"hello-1.2.0-x86_64.msi":      "Hello",
		"hello-year-1.2.0-x86_64.msi": "Hello 2024",
	} {
		props, err := msiProperties(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		if props["ProductName"] != name || props["ProductVersion"] != "1.2.0" {
			t.Errorf("%s: ProductName %q, ProductVersion %q", file, props["ProductName"], props["ProductVersion"])
		}
	}
	if _, err := msiProperties(writeExe(t)); err == nil {
		t.Error("a file that is not an msi was read")
	}
}

// Strict rules refuse an item they cannot vouch for, and the refusal writes
// nothing.
func TestImportStrictRefusals(t *testing.T) {
	check := writeTemp(t, "check.yaml", "registry: {name: Tool}\n")
	appx := writeTemp(t, "appx.yaml", "appx: {name: Tool, version: 1.0}\n")
	uninst := writeTemp(t, "u.yaml", "type: exe\n")
	msix := writeTemp(t, "tool.msix", "x")
	year, _ := filepath.Abs(filepath.Join("testdata", "hello-year-1.2.0-x86_64.msi"))
	base := []string{"--name", "hello", "--version", "1.2.0", "--rules", "strict"}
	for _, tc := range []struct {
		name string
		src  string
		args []string
		want string
	}{
		{"exe without check", writeExe(t), []string{"--uninstaller", uninst}, "needs --check"},
		{"exe without uninstaller", writeExe(t), []string{"--check", check}, "needs --check"},
		{"msi with a versioned name", year, nil, `"Hello 2024"`},
		{"msix with an uninstaller", msix, []string{"--check", appx, "--uninstaller", uninst}, "takes no uninstaller"},
		{"msix without a check", msix, nil, "needs --check"},
		{"unknown rules", writeExe(t), []string{"--rules", "lax"}, "unknown rules"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			code, stderr := runImportArgs(repo, tc.src, append(base, tc.args...)...)
			if code != 1 || !strings.Contains(stderr, tc.want) {
				t.Fatalf("exit %d, stderr %q, want 1 and %q", code, stderr, tc.want)
			}
			if got := snapshot(t, repo); len(got) != 0 {
				t.Errorf("wrote %v", got)
			}
		})
	}
}

// Under strict rules an msi gets a registry check from its Property table,
// and the item is exactly the one the handoff shows.
func TestImportStrictMSI(t *testing.T) {
	repo := immutableRepo(t)
	writeImportYAML(t, repo, "item_path: packages-info/{catalog}/{name}.yaml\ninstaller_path: packages/{name}/{name}-{version}{ext}\nimmutable_installers: true\nrules: strict\n")
	frag := writeTemp(t, "frag.yaml", "display_name: Hello\n")
	src, _ := filepath.Abs(filepath.Join("testdata", "hello-1.2.0-x86_64.msi"))
	code, stdout, stderr := runImportOut(repo, src, append(helloArgs, "--item", frag, "--argument", "ALLUSERS=1")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	res := decodeResult(t, stdout)
	body, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(body)); res.SHA256 != got {
		t.Fatalf("sha256 %s, want %s", res.SHA256, got)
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
  location: packages/hello/hello-1.2.0.msi
  hash: ` + res.SHA256 + `
  arguments:
  - ALLUSERS=1
uninstaller:
  type: msi
  location: packages/hello/hello-1.2.0.msi
  hash: ` + res.SHA256 + "\n"
	data, _ := os.ReadFile(filepath.Join(repo, "packages-info", "testing", "hello.yaml"))
	if string(data) != want {
		t.Errorf("item =\n%s\nwant\n%s", data, want)
	}
	if !fileExists(repo, "packages/hello/hello-1.2.0.msi") {
		t.Errorf("wrote %v", snapshot(t, repo))
	}
}
