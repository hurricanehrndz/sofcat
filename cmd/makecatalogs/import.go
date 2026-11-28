package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/hurricanehrndz/sofcat/pkg/admin"
	"github.com/hurricanehrndz/sofcat/pkg/catalog"
	"github.com/hurricanehrndz/sofcat/pkg/placement"
	"go.yaml.in/yaml/v4"
)

const importUsage = `Usage: makecatalogs import [options] <repo_path> <installer>

Adds an installer to the repository, like Munki's munkiimport. It copies
<installer> to <repo_path>/<prefix>/<name>/ and writes
<repo_path>/packages-info/<name>.yaml with its type, location, sha256 hash
and version; msi and nupkg items get an uninstaller too. A .nupkg's nuspec
supplies the name (its id), version, display_name (title), description,
developer (authors) and installer.package_id, and the options replace them.
Other types need --name and --version. It writes nothing when a file it
would write exists, unless --force. Add a check block and any arguments the
type needs, then run makecatalogs.

Options:
`

// importTypes maps a file extension to the installer type it imports as.
var importTypes = map[string]string{
	".msi":   "msi",
	".exe":   "exe",
	".ps1":   "ps1",
	".msix":  "msix",
	".nupkg": "nupkg",
}

func runImport(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("import", importUsage, stderr)
	name := flags.String("name", "", "item_name (default: a nupkg's id)")
	ver := flags.String("version", "", "item version (default: a nupkg's version)")
	displayName := flags.String("display-name", "", "display_name (default: a nupkg's title)")
	catalogName := flags.String("catalog", "testing", "catalog the item belongs to")
	typ := flags.String("type", "", "installer type: msi, exe, ps1, msix or nupkg (default: from the file extension)")
	prefix := flags.String("location-prefix", "packages/apps", "repo-relative directory the installer is copied under, in <name>/")
	force := flags.Bool("force", false, "replace an existing installer copy or packages-info file")
	positional, code := parseArgs(flags, args, 2)
	if code >= 0 {
		return code
	}
	repo, src := positional[0], positional[1]

	info, err := importInfo(src, *typ, *name, *ver, *displayName, *catalogName)
	if err != nil {
		return fail(stderr, err)
	}
	location := path.Join(filepath.ToSlash(*prefix), info.ItemName, filepath.Base(src))
	if err = checkRepoPath(location); err != nil {
		return fail(stderr, err)
	}
	dest := filepath.Join(repo, filepath.FromSlash(location))
	infoPath := filepath.Join(repo, "packages-info", info.ItemName+".yaml")
	same, err := samePath(src, dest)
	if err != nil {
		return fail(stderr, err)
	}
	if !*force {
		existing := []string{infoPath}
		if !same {
			existing = append(existing, dest)
		}
		for _, p := range existing {
			if _, statErr := os.Lstat(p); statErr == nil {
				return fail(stderr, fmt.Errorf("%s exists; pass --force to replace it", p))
			}
		}
	}

	hash, err := copyHashed(src, dest, same)
	if err != nil {
		return fail(stderr, err)
	}
	inst := catalog.InstallerItem{Type: info.Item.Installer.Type, Location: location, Hash: hash, PackageID: info.Item.Installer.PackageID}
	info.Item.Installer = inst
	if inst.Type == "msi" || inst.Type == "nupkg" {
		info.Item.Uninstaller = catalog.InstallerItem{Type: inst.Type, Location: location, Hash: hash}
	}
	var data bytes.Buffer
	enc := yaml.NewEncoder(&data)
	enc.SetIndent(2)
	err = enc.Encode(info)
	if err == nil {
		err = enc.Close()
	}
	if err == nil {
		err = os.MkdirAll(filepath.Dir(infoPath), 0o755)
	}
	if err == nil {
		err = os.WriteFile(infoPath, data.Bytes(), 0o644)
	}
	if err != nil {
		if !same {
			_ = os.Remove(dest)
		}
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "Copied %s\nWrote %s\n", location, filepath.ToSlash(filepath.Join("packages-info", info.ItemName+".yaml")))
	if inst.Type != "nupkg" {
		_, _ = fmt.Fprintln(stderr, "note: add a check block (registry, file or script) before publishing; sofcat cannot tell otherwise whether the item is installed")
	}
	return 0
}

// importInfo builds the item import writes, from the nuspec of a nupkg and
// the flags, which win. It checks the item name, version and type.
func importInfo(src, typ, name, ver, displayName, catalogName string) (admin.PackageInfo, error) {
	if typ == "" {
		typ = importTypes[strings.ToLower(filepath.Ext(src))]
		if typ == "" {
			return admin.PackageInfo{}, fmt.Errorf("cannot tell the installer type of %s; pass --type", filepath.Base(src))
		}
	} else if !isImportType(typ) {
		return admin.PackageInfo{}, fmt.Errorf("unknown installer type %q", typ)
	}

	var info admin.PackageInfo
	info.Item.Installer.Type = typ
	if typ == "nupkg" {
		spec, err := readNuspecMeta(src)
		if err != nil {
			return admin.PackageInfo{}, fmt.Errorf("%s: %w", filepath.Base(src), err)
		}
		info.ItemName = spec.ID
		info.Item.Version = spec.Version
		info.Item.DisplayName = spec.Title
		info.Item.Description = spec.Description
		info.Item.Developer = spec.Authors
		info.Item.Installer.PackageID = spec.ID
	}
	if name != "" {
		info.ItemName = name
	}
	if ver != "" {
		info.Item.Version = ver
	}
	if displayName != "" {
		info.Item.DisplayName = displayName
	}
	info.Catalog = catalogName

	switch {
	case info.ItemName == "":
		return admin.PackageInfo{}, errors.New("no item name; pass --name")
	case info.Item.Version == "":
		return admin.PackageInfo{}, errors.New("no version; pass --version")
	}
	// The name is a file name under packages-info and a directory under the
	// prefix, so it must be one segment.
	if strings.Contains(info.ItemName, "/") {
		return admin.PackageInfo{}, fmt.Errorf("item name %q has a /", info.ItemName)
	}
	if err := placement.CheckSegment(info.ItemName); err != nil {
		return admin.PackageInfo{}, fmt.Errorf("item name: %w", err)
	}
	if catalogName == "" || strings.ContainsAny(catalogName, `/\:`) || catalogName == "." || catalogName == ".." {
		return admin.PackageInfo{}, fmt.Errorf("invalid catalog name %q", catalogName)
	}
	return info, nil
}

func isImportType(typ string) bool {
	for _, t := range importTypes {
		if t == typ {
			return true
		}
	}
	return false
}

// checkRepoPath refuses a location that leaves the repository or that
// Windows cannot hold.
func checkRepoPath(location string) error {
	if path.IsAbs(location) || strings.Contains(location, `\`) {
		return fmt.Errorf("location %q is not a relative slash path", location)
	}
	for _, seg := range strings.Split(location, "/") {
		if err := placement.CheckSegment(seg); err != nil {
			return fmt.Errorf("location %q: %w", location, err)
		}
	}
	return nil
}

// samePath reports whether src and dest name one existing file, so an
// installer already in place is hashed and not copied onto itself.
func samePath(src, dest string) (bool, error) {
	a, err := os.Stat(src)
	if err != nil {
		return false, err
	}
	b, err := os.Stat(dest)
	if err != nil {
		return false, nil //nolint:nilerr // a missing dest is simply not the same file
	}
	return os.SameFile(a, b), nil
}

// copyHashed copies src to dest, or with inPlace only reads it, and returns
// its lowercase hex sha256. A failed copy removes the partial dest.
func copyHashed(src, dest string, inPlace bool) (string, error) {
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	sum := sha256.New()
	if inPlace {
		if _, err = io.Copy(sum, in); err != nil {
			return "", err
		}
		return fmt.Sprintf("%x", sum.Sum(nil)), nil
	}
	if err = os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	out, err := os.Create(dest)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(io.MultiWriter(out, sum), in)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		_ = os.Remove(dest)
		return "", err
	}
	return fmt.Sprintf("%x", sum.Sum(nil)), nil
}

// nuspecMeta is the part of a nuspec import copies into the item. The agent
// has its own reader (pkg/installer), which this command must not import.
type nuspecMeta struct {
	ID          string `xml:"metadata>id"`
	Version     string `xml:"metadata>version"`
	Title       string `xml:"metadata>title"`
	Description string `xml:"metadata>description"`
	Authors     string `xml:"metadata>authors"`
}

// readNuspecMeta reads the one .nuspec at the root of the nupkg at src.
func readNuspecMeta(src string) (nuspecMeta, error) {
	zr, err := zip.OpenReader(src)
	if err != nil {
		return nuspecMeta{}, err
	}
	defer func() { _ = zr.Close() }()
	var found *zip.File
	for _, f := range zr.File {
		if !strings.Contains(f.Name, "/") && strings.HasSuffix(strings.ToLower(f.Name), ".nuspec") {
			if found != nil {
				return nuspecMeta{}, errors.New("package has more than one .nuspec")
			}
			found = f
		}
	}
	if found == nil {
		return nuspecMeta{}, errors.New("package has no .nuspec")
	}
	rc, err := found.Open()
	if err != nil {
		return nuspecMeta{}, err
	}
	defer func() { _ = rc.Close() }()
	var spec nuspecMeta
	if err := xml.NewDecoder(rc).Decode(&spec); err != nil {
		return nuspecMeta{}, fmt.Errorf("unable to read the nuspec: %w", err)
	}
	for _, s := range []*string{&spec.ID, &spec.Version, &spec.Title, &spec.Description, &spec.Authors} {
		*s = strings.TrimSpace(*s)
	}
	return spec, nil
}
