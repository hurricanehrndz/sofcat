package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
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

--item-path and --installer-path are templates over {name}, {version},
{catalog}, {ext} (the installer's extension, dot included) and {basename},
for example packages-info/{catalog}/{name}.yaml and
packages/{name}/{name}-{version}{ext}. With one set, name and version may
hold only letters, digits, . _ and -. <repo_path>/import.yaml may set
item_path and installer_path; a flag wins over the file, and the file over
the defaults. --installer-path replaces --location-prefix, so the two
cannot be combined on the command line.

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
	itemTmpl := flags.String("item-path", "", "item file template under packages-info, ending in .yaml (default packages-info/{name}.yaml)")
	instTmpl := flags.String("installer-path", "", "installer path template (default <location-prefix>/{name}/{basename})")
	force := flags.Bool("force", false, "replace an existing installer copy or packages-info file")
	positional, code := parseArgs(flags, args, 2)
	if code >= 0 {
		return code
	}
	repo, src := positional[0], positional[1]
	if err := applyImportConfig(flags, repo, itemTmpl, instTmpl); err != nil {
		return fail(stderr, err)
	}

	info, err := importInfo(src, *typ, *name, *ver, *displayName, *catalogName)
	if err != nil {
		return fail(stderr, err)
	}
	location := path.Join(filepath.ToSlash(*prefix), info.ItemName, filepath.Base(src))
	infoRel := "packages-info/" + info.ItemName + ".yaml"
	if *itemTmpl != "" || *instTmpl != "" {
		if location, infoRel, err = renderPaths(info, src, *itemTmpl, *instTmpl, location, infoRel); err != nil {
			return fail(stderr, err)
		}
	}
	if err = checkRepoPath(location); err != nil {
		return fail(stderr, err)
	}
	dest := filepath.Join(repo, filepath.FromSlash(location))
	infoPath := filepath.Join(repo, filepath.FromSlash(infoRel))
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
	data, err := encodeItem(info)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(infoPath), 0o755)
	}
	if err == nil {
		err = os.WriteFile(infoPath, data, 0o644)
	}
	if err != nil {
		if !same {
			_ = os.Remove(dest)
		}
		return fail(stderr, err)
	}
	_, _ = fmt.Fprintf(stdout, "Copied %s\nWrote %s\n", location, infoRel)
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

// importConfig is <repo>/import.yaml. A key it leaves out keeps the default.
type importConfig struct {
	ItemPath      string `yaml:"item_path"`
	InstallerPath string `yaml:"installer_path"`
}

// readImportConfig reads the repo's import.yaml; a missing file is no config.
func readImportConfig(repo string) (importConfig, error) {
	var cfg importConfig
	body, err := os.ReadFile(filepath.Join(repo, "import.yaml"))
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err = dec.Decode(&cfg); err != nil && !errors.Is(err, io.EOF) {
		return importConfig{}, fmt.Errorf("import.yaml: %w", err)
	}
	return cfg, nil
}

// applyImportConfig fills the options the command line left unset from the
// repo's import.yaml. A location prefix on the command line also stands in
// for the file's installer_path.
func applyImportConfig(flags *flag.FlagSet, repo string, itemTmpl, instTmpl *string) error {
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["installer-path"] && set["location-prefix"] {
		return errors.New("--installer-path replaces --location-prefix; pass one")
	}
	cfg, err := readImportConfig(repo)
	if err != nil {
		return err
	}
	if !set["item-path"] {
		*itemTmpl = cfg.ItemPath
	}
	if !set["installer-path"] && !set["location-prefix"] {
		*instTmpl = cfg.InstallerPath
	}
	return nil
}

// templateSafe is what a name or version may hold once a template puts it in
// a path. 5.10.0 takes any name CheckSegment does, so only a template needs it.
var templateSafe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// renderPaths expands the path templates that are set; the other path keeps
// its default. The item path must be a .yaml file under packages-info.
func renderPaths(info admin.PackageInfo, src, itemTmpl, instTmpl, location, itemRel string) (string, string, error) {
	for what, v := range map[string]string{"item name": info.ItemName, "version": info.Item.Version} {
		if !templateSafe.MatchString(v) {
			return "", "", fmt.Errorf("%s %q may hold only letters, digits, . _ and - in a path template", what, v)
		}
	}
	r := strings.NewReplacer("{name}", info.ItemName, "{version}", info.Item.Version, "{catalog}", info.Catalog,
		"{ext}", filepath.Ext(src), "{basename}", filepath.Base(src))
	render := func(tmpl string) (string, error) {
		out := r.Replace(tmpl)
		if strings.ContainsAny(out, "{}") {
			return "", fmt.Errorf("path template %q has an unknown {placeholder}", tmpl)
		}
		return out, checkRepoPath(out)
	}
	var err error
	if instTmpl != "" {
		if location, err = render(instTmpl); err != nil {
			return "", "", err
		}
	}
	if itemTmpl != "" {
		if itemRel, err = render(itemTmpl); err != nil {
			return "", "", err
		}
		if !strings.HasPrefix(itemRel, "packages-info/") || !strings.HasSuffix(itemRel, ".yaml") {
			return "", "", fmt.Errorf("item path %q must be a .yaml file under packages-info/", itemRel)
		}
	}
	return location, itemRel, nil
}

// itemKeyRank orders an item's top-level keys: the identity first, then the
// content in catalog.Item's order, then check, installer and uninstaller.
var itemKeyRank = map[string]int{"item_name": 0, "catalog": 1, "version": 2, "check": 4, "installer": 5, "uninstaller": 6}

// encodeItem encodes info with its keys in itemKeyRank order and sequences
// aligned with their key, as the item files in a repo are written.
func encodeItem(info admin.PackageInfo) ([]byte, error) {
	var doc yaml.Node
	if err := doc.Encode(info); err != nil {
		return nil, err
	}
	pairs := make([][2]*yaml.Node, 0, len(doc.Content)/2)
	for i := 0; i < len(doc.Content); i += 2 {
		pairs = append(pairs, [2]*yaml.Node{doc.Content[i], doc.Content[i+1]})
	}
	rank := func(p [2]*yaml.Node) int {
		if r, ok := itemKeyRank[p[0].Value]; ok {
			return r
		}
		return 3
	}
	slices.SortStableFunc(pairs, func(a, b [2]*yaml.Node) int { return rank(a) - rank(b) })
	doc.Content = doc.Content[:0]
	for _, p := range pairs {
		doc.Content = append(doc.Content, p[0], p[1])
	}
	var data bytes.Buffer
	enc := yaml.NewEncoder(&data)
	enc.SetIndent(2)
	enc.CompactSeqIndent()
	err := errors.Join(enc.Encode(&doc), enc.Close())
	return data.Bytes(), err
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
