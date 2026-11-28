package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hurricanehrndz/sofcat/pkg/admin"
	"go.yaml.in/yaml/v4"
)

// writeNupkg writes a nupkg whose root nuspec has the given metadata.
func writeNupkg(t *testing.T, dir, id, ver string) string {
	t.Helper()
	path := filepath.Join(dir, id+"."+ver+".nupkg")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create(id + ".nuspec")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(w, `<?xml version="1.0"?>
<package xmlns="http://schemas.microsoft.com/packaging/2015/06/nuspec.xsd">
  <metadata><id>%s</id><version>%s</version><title>Hello Tool</title>
  <authors>Example Corp</authors><description>A tiny CLI.</description></metadata>
</package>`, id, ver)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func readInfo(t *testing.T, repo, name string) admin.PackageInfo {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(repo, "packages-info", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var info admin.PackageInfo
	if err := yaml.Unmarshal(data, &info); err != nil {
		t.Fatal(err)
	}
	return info
}

// An imported nupkg must compile and pass -check as written, since the
// nuspec supplies everything a nupkg item needs.
func TestImportNupkgPassesCheck(t *testing.T) {
	repo := t.TempDir()
	src := writeNupkg(t, t.TempDir(), "hello", "1.2.0")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"import", repo, src}, &stdout, &stderr); code != 0 {
		t.Fatalf("import exit %d: %s", code, stderr.String())
	}

	info := readInfo(t, repo, "hello")
	data, _ := os.ReadFile(src)
	want := fmt.Sprintf("%x", sha256.Sum256(data))
	loc := "packages/apps/hello/hello.1.2.0.nupkg"
	if info.ItemName != "hello" || info.Catalog != "testing" || info.Item.Version != "1.2.0" ||
		info.Item.DisplayName != "Hello Tool" || info.Item.Developer != "Example Corp" {
		t.Errorf("metadata = %+v", info)
	}
	if in := info.Item.Installer; in.Type != "nupkg" || in.Location != loc || in.Hash != want || in.PackageID != "hello" {
		t.Errorf("installer = %+v", in)
	}
	if un := info.Item.Uninstaller; un.Location != loc || un.Hash != want {
		t.Errorf("uninstaller = %+v", un)
	}
	if copied, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(loc))); err != nil || !bytes.Equal(copied, data) {
		t.Errorf("copy differs from the source: %v", err)
	}
	stderr.Reset()
	if code := run([]string{"-check", repo}, &stdout, &stderr); code != 0 {
		t.Fatalf("check exit %d: %s", code, stderr.String())
	}
}

// A refused import must leave the repository as it was, so it can be rerun.
func TestImportRefusalsWriteNothing(t *testing.T) {
	src := filepath.Join(t.TempDir(), "setup.exe")
	if err := os.WriteFile(src, []byte("MZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no name", []string{"--version", "1.0"}, "--name"},
		{"no version", []string{"--name", "tool"}, "--version"},
		{"bad name", []string{"--name", "a/b", "--version", "1.0"}, "has a /"},
		{"bad type", []string{"--name", "tool", "--version", "1.0", "--type", "dmg"}, "unknown installer type"},
		{"escaping prefix", []string{"--name", "tool", "--version", "1.0", "--location-prefix", "../out"}, "segment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := t.TempDir()
			var stdout, stderr bytes.Buffer
			args := append([]string{"import", repo, src}, tc.args...)
			if code := run(args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("exit %d, stderr %q, want 1 and %q", code, stderr.String(), tc.want)
			}
			if got := snapshot(t, repo); len(got) != 0 {
				t.Errorf("wrote %v", got)
			}
		})
	}

	t.Run("existing file", func(t *testing.T) {
		repo := t.TempDir()
		args := []string{"import", repo, src, "--name", "tool", "--version", "1.0"}
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("first import exit %d: %s", code, stderr.String())
		}
		before := snapshot(t, repo)
		if code := run(append(args[:len(args):len(args)], "--version", "2.0"), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "--force") {
			t.Fatalf("second import exit %d: %s", code, stderr.String())
		}
		if after := snapshot(t, repo); fmt.Sprint(after) != fmt.Sprint(before) {
			t.Errorf("refused import changed the repo")
		}
		if code := run(append(args[:len(args):len(args)], "--version", "2.0", "--force"), &stdout, &stderr); code != 0 {
			t.Fatalf("forced import exit %d: %s", code, stderr.String())
		}
		if v := readInfo(t, repo, "tool").Item.Version; v != "2.0" {
			t.Errorf("forced version = %q", v)
		}
	})
}

// An installer already at its repository location is hashed, not copied
// onto itself, which would truncate it.
func TestImportInPlace(t *testing.T) {
	repo := t.TempDir()
	dir := filepath.Join(repo, "packages", "apps", "tool")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(dir, "tool.msi")
	if err := os.WriteFile(src, []byte("msi bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"import", repo, src, "--name", "tool", "--version", "1.0"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if data, _ := os.ReadFile(src); string(data) != "msi bytes" {
		t.Errorf("installer now %q", data)
	}
	info := readInfo(t, repo, "tool")
	if info.Item.Installer.Type != "msi" || info.Item.Uninstaller.Type != "msi" ||
		info.Item.Installer.Hash != fmt.Sprintf("%x", sha256.Sum256([]byte("msi bytes"))) {
		t.Errorf("item = %+v", info.Item)
	}
}
