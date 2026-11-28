package main

import (
	"archive/zip"
	"bytes"
	"cmp"
	"crypto/sha1" //nolint:gosec // git-fat names its objects by sha1
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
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
item_path, installer_path, uninstaller_script_path, immutable_installers,
rules and validate; a flag of the same name wins over the file, and the file
over the defaults. --installer-path replaces --location-prefix, so the two
cannot be combined on the command line.

--check and --uninstaller take a YAML or JSON file holding the block's
contents (for example registry: {name: Hello}). --uninstaller-script copies
a ps1 under --uninstaller-script-path (default
packages/{name}/{name}-{version}-uninstall.ps1) and makes it the uninstaller; it cannot be combined
with --uninstaller. --argument and --success-code, each repeatable, set the
installer's. --item takes a YAML or JSON file with display_name, description,
developer, category, icon_name, dependencies, blocking_apps, restart_action,
preinstall_script and postinstall_script; it beats a nuspec and the options
beat it.

--json prints one object on stdout: status (imported, refused or unchanged),
reason, paths (the repo-relative files written, the item first), location
and sha256. The exit code is 0 for imported, 1 for refused, 2 for a usage
error and 3 for unchanged, with or without --json. --dry-run reports the
same and writes nothing. --validate runs the makecatalogs -check on the repo
after writing; if it fails, the import removes the files it copied, puts back
the ones --force replaced and restores the item file as it was.

--immutable-installers makes
an installer and an uninstaller script, once published, permanent: a file
missing is copied, one with the same bytes (or a git-fat stub for them) is
reused and not reported as written, and one with other bytes is refused,
even with --force, which then replaces only the item file. When the
installer's path holds its bytes (or a stub) and an item in any catalog has
its location and hash, nothing is written and the status is unchanged,
whatever the other options say: a script or check changed since, or added,
ships with the next version. Put {version} in the installer path, or every
update is refused.

--rules strict refuses what the repo's
items need to be complete, and writes nothing when it does. An exe or ps1
needs --check and --uninstaller or --uninstaller-script. An msi given no
--check gets a registry check on its ProductName and ProductVersion, read
from its Property table, and keeps its own uninstaller; it is refused when
the ProductName has a version, a year or the --version in it, since the check
would match one release only. An msix needs a --check with appx name and
version, and takes no uninstaller. A nupkg is as without rules.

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

// importArgs is what the command line and import.yaml say.
type importArgs struct {
	importConfig
	repo, src                     string
	name, ver, displayName        string
	catalog, typ, prefix          string
	checkFile, uninstFile, script string
	itemFile                      string
	arguments                     stringList
	successCodes                  intList
	force, dryRun, json           bool
}

// The statuses of an import's result, and the exit code of each.
const (
	statusImported = "imported"
	statusRefused  = "refused"
	// statusUnchanged is not an error, so a caller can tell it from a refusal.
	statusUnchanged = "unchanged"
)

// importExit is the exit code of each status; usage errors exit 2.
var importExit = map[string]int{statusImported: 0, statusRefused: 1, statusUnchanged: 3}

// importResult is the object --json prints.
type importResult struct {
	Status   string   `json:"status"`
	Reason   string   `json:"reason,omitempty"`
	Paths    []string `json:"paths"` // repo-relative, item file first, only what was written
	Location string   `json:"location"`
	SHA256   string   `json:"sha256"`
}

func runImport(args []string, stdout, stderr io.Writer) int {
	flags := newFlagSet("import", importUsage, stderr)
	var a importArgs
	flags.StringVar(&a.name, "name", "", "item_name (default: a nupkg's id)")
	flags.StringVar(&a.ver, "version", "", "item version (default: a nupkg's version)")
	flags.StringVar(&a.displayName, "display-name", "", "display_name (default: a nupkg's title)")
	flags.StringVar(&a.catalog, "catalog", "testing", "catalog the item belongs to")
	flags.StringVar(&a.typ, "type", "", "installer type: msi, exe, ps1, msix or nupkg (default: from the file extension)")
	flags.StringVar(&a.prefix, "location-prefix", "packages/apps", "repo-relative directory the installer is copied under, in <name>/")
	flags.StringVar(&a.ItemPath, "item-path", "", "item file template under packages-info, ending in .yaml (default packages-info/{name}.yaml)")
	flags.StringVar(&a.InstallerPath, "installer-path", "", "installer path template (default <location-prefix>/{name}/{basename})")
	flags.StringVar(&a.UninstallerScriptPath, "uninstaller-script-path", "", "uninstaller script path template (default "+defaultScriptTmpl+")")
	flags.StringVar(&a.checkFile, "check", "", "YAML or JSON `file` holding the item's check block")
	flags.StringVar(&a.uninstFile, "uninstaller", "", "YAML or JSON `file` holding the item's uninstaller block")
	flags.StringVar(&a.script, "uninstaller-script", "", "ps1 `file` to copy and use as the uninstaller")
	flags.StringVar(&a.itemFile, "item", "", "YAML or JSON `file` of item fields to merge (display_name, description, ...)")
	flags.Var(&a.arguments, "argument", "installer argument; repeat for several")
	flags.Var(&a.successCodes, "success-code", "installer exit code that counts as success; repeat for several")
	flags.BoolVar(&a.Immutable, "immutable-installers", false, "never replace an installer or uninstaller script with other bytes, even with --force; report an item already in a catalog as unchanged")
	flags.StringVar(&a.Rules, "rules", "", "per-type rules: strict, or empty for none")
	flags.BoolVar(&a.Validate, "validate", false, "run the makecatalogs -check on the repo after writing; undo the import if it fails")
	flags.BoolVar(&a.force, "force", false, "replace an existing installer copy or packages-info file")
	flags.BoolVar(&a.dryRun, "dry-run", false, "report what would be written, and write nothing")
	flags.BoolVar(&a.json, "json", false, "print one JSON object with the status, paths written, location and sha256")
	positional, code := parseArgs(flags, args, 2)
	if code >= 0 {
		return code
	}
	a.repo, a.src = positional[0], positional[1]
	if a.script != "" && a.uninstFile != "" {
		_, _ = fmt.Fprintln(stderr, "makecatalogs: --uninstaller and --uninstaller-script cannot be combined")
		return 2
	}
	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["installer-path"] && set["location-prefix"] {
		_, _ = fmt.Fprintln(stderr, "makecatalogs: --installer-path replaces --location-prefix; pass one")
		return 2
	}
	if err := applyImportConfig(set, a.repo, &a.importConfig); err != nil {
		return reportImport(&a, nil, err, stdout, stderr)
	}

	plan, err := planImport(&a)
	if err == nil && !a.dryRun && !plan.unchanged {
		err = plan.apply(a.Validate)
	}
	return reportImport(&a, plan, err, stdout, stderr)
}

// reportImport prints the outcome, as JSON or text, and returns the exit
// code. plan is nil when the import was refused before it was complete.
func reportImport(a *importArgs, plan *importPlan, err error, stdout, stderr io.Writer) int {
	res := importResult{Status: statusImported, Paths: []string{}}
	if plan != nil {
		res.Location, res.SHA256 = plan.files[0].rel, plan.files[0].hash
	}
	switch {
	case err != nil:
		res.Status, res.Reason = statusRefused, err.Error()
	case plan.unchanged:
		res.Status = statusUnchanged
	default:
		res.Paths = plan.paths()
	}
	if a.json {
		_ = json.NewEncoder(stdout).Encode(res)
	}
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "makecatalogs:", err)
		return importExit[res.Status]
	}
	if plan.unchanged {
		if !a.json {
			_, _ = fmt.Fprintf(stdout, "Unchanged: an item already has %s with this hash\n", res.Location)
		}
		return importExit[res.Status]
	}
	if !a.json {
		verb := "Copied %s\nWrote %s\n"
		if a.dryRun {
			verb = "Would copy %s\nWould write %s\n"
		}
		_, _ = fmt.Fprintf(stdout, verb, res.Location, plan.infoRel)
	}
	if plan.info.Item.Installer.Type != "nupkg" && reflect.ValueOf(plan.info.Item.Check).IsZero() {
		_, _ = fmt.Fprintln(stderr, "note: add a check block (registry, file or script) before publishing; sofcat cannot tell otherwise whether the item is installed")
	}
	return 0
}

// importFile is a file import copies into the repo.
type importFile struct {
	src, rel, dest, hash string
	same                 bool // src already is dest
}

// importPlan is everything import will write, worked out before it writes.
type importPlan struct {
	repo      string
	info      admin.PackageInfo
	infoRel   string
	infoPath  string
	unchanged bool         // an item in a catalog already has this installer
	data      []byte       // the encoded item
	files     []importFile // the installer first, then any uninstaller script
}

// paths lists what apply writes: the item file, then each file it copies.
func (p *importPlan) paths() []string {
	paths := []string{p.infoRel}
	for _, f := range p.files {
		if !f.same {
			paths = append(paths, f.rel)
		}
	}
	return paths
}

// planImport checks the arguments and works out the files and the item,
// writing nothing. It refuses a file that exists, unless a.force; the plan
// comes back with that refusal, since it knows the location and hash.
func planImport(a *importArgs) (*importPlan, error) {
	info, err := importInfo(a.src, a.typ, a.name, a.ver, a.displayName, a.catalog)
	if err != nil {
		return nil, err
	}
	location := path.Join(filepath.ToSlash(a.prefix), info.ItemName, filepath.Base(a.src))
	infoRel := "packages-info/" + info.ItemName + ".yaml"
	scriptRel := ""
	if a.ItemPath != "" || a.InstallerPath != "" || a.script != "" {
		if scriptRel, location, infoRel, err = renderPaths(info, a.src, a.script, a.importConfig, location, infoRel); err != nil {
			return nil, err
		}
	}
	if err = checkRepoPath(location); err != nil {
		return nil, err
	}
	p := &importPlan{repo: a.repo, info: info, infoRel: infoRel, infoPath: filepath.Join(a.repo, filepath.FromSlash(infoRel))}
	p.files = []importFile{{src: a.src, rel: location}}
	if scriptRel != "" {
		p.files = append(p.files, importFile{src: a.script, rel: scriptRel})
	}
	if err = checkDistinct(p.files); err != nil {
		return nil, err
	}
	if err = p.hashFile(0); err != nil {
		return nil, err
	}
	if a.Immutable {
		if err = p.reuseOrRefuse(a, 0); err != nil {
			return p, err
		}
		// A published installer is the whole release: its item stays as it
		// is, whatever the other inputs now say, so a script or check edited
		// since ships with the next version, at that version's paths.
		if p.unchanged = p.files[0].same && cataloged(a.repo, location, p.files[0].hash); p.unchanged {
			return p, nil
		}
	}
	if err = applyItemContent(&p.info, a.itemFile, a.checkFile, a.displayName); err != nil {
		return nil, err
	}
	if err = checkRules(a, &p.info); err != nil {
		return nil, err
	}
	var uninst catalog.InstallerItem
	if a.uninstFile != "" {
		if err = readBlock(a.uninstFile, &uninst); err != nil {
			return nil, err
		}
	}
	for i := 1; i < len(p.files); i++ {
		if err = p.hashFile(i); err != nil {
			return nil, err
		}
	}

	return p, p.finish(a, uninst, scriptRel)
}

// hashFile fills in p.files[i]'s destination, whether it is its source
// already, and its hash.
func (p *importPlan) hashFile(i int) (err error) {
	f := &p.files[i]
	f.dest = filepath.Join(p.repo, filepath.FromSlash(f.rel))
	if f.same, err = samePath(f.src, f.dest); err != nil {
		return err
	}
	f.hash, err = copyHashed(f.src, "", true)
	return err
}

// checkDistinct refuses two files at one path, compared without case since
// Windows ignores it, and a file where makecatalogs keeps its own: import.yaml
// and the catalogs/ and packages-info/ directories.
func checkDistinct(files []importFile) error {
	seen := map[string]bool{}
	for _, f := range files {
		lower := strings.ToLower(f.rel)
		if lower == "import.yaml" || strings.HasPrefix(lower, "catalogs/") || strings.HasPrefix(lower, "packages-info/") {
			return fmt.Errorf("%s is reserved for makecatalogs; choose another path", f.rel)
		}
		if seen[lower] {
			return fmt.Errorf("the installer and the uninstaller script have the same path, %s", f.rel)
		}
		seen[lower] = true
	}
	return nil
}

// finish applies immutable_installers to the uninstaller script, then builds
// the item and refuses what exists.
func (p *importPlan) finish(a *importArgs, uninst catalog.InstallerItem, scriptRel string) error {
	location := p.files[0].rel
	var err error
	if a.Immutable {
		for i := 1; i < len(p.files); i++ {
			if err = p.reuseOrRefuse(a, i); err != nil {
				return err
			}
		}
	}

	inst := catalog.InstallerItem{
		Type: p.info.Item.Installer.Type, Location: location, Hash: p.files[0].hash,
		PackageID: p.info.Item.Installer.PackageID, Arguments: a.arguments, SuccessCodes: a.successCodes,
	}
	p.info.Item.Installer = inst
	if inst.Type == "msi" || inst.Type == "nupkg" {
		p.info.Item.Uninstaller = catalog.InstallerItem{Type: inst.Type, Location: location, Hash: inst.Hash}
	}
	if a.uninstFile != "" {
		p.info.Item.Uninstaller = uninst
	}
	if scriptRel != "" {
		p.info.Item.Uninstaller = catalog.InstallerItem{Type: "ps1", Location: scriptRel, Hash: p.files[1].hash}
	}
	if p.data, err = encodeItem(p.info); err != nil {
		return err
	}
	if !a.force {
		for _, e := range p.paths() {
			if _, statErr := os.Lstat(filepath.Join(a.repo, filepath.FromSlash(e))); statErr == nil {
				return fmt.Errorf("%s exists; pass --force to replace it", filepath.Join(a.repo, filepath.FromSlash(e)))
			}
		}
	}
	return nil
}

// versioned matches a product name that carries a version or a year, which a
// registry check on the name would match for one release only.
var versioned = regexp.MustCompile(`\d+(\.\d+)+|\b(19|20)\d{2}\b`)

// checkRules applies the per-type rules of --rules strict to the item, and
// gives an msi without a check a registry check from its Property table.
func checkRules(a *importArgs, info *admin.PackageInfo) error {
	switch a.Rules {
	case "":
		return nil
	case "strict":
	default:
		return fmt.Errorf("unknown rules %q; use strict or leave it empty", a.Rules)
	}
	item := &info.Item
	hasUninst := a.uninstFile != "" || a.script != ""
	switch typ := item.Installer.Type; typ {
	case "exe", "ps1":
		if reflect.ValueOf(item.Check).IsZero() || !hasUninst {
			return fmt.Errorf("rules strict: an %s needs --check and --uninstaller or --uninstaller-script", typ)
		}
	case "msi":
		if a.checkFile != "" {
			return nil
		}
		props, err := msiProperties(a.src)
		if err != nil {
			return fmt.Errorf("rules strict: %s: %w", filepath.Base(a.src), err)
		}
		name, ver := props["ProductName"], props["ProductVersion"]
		if name == "" || ver == "" {
			return errors.New("rules strict: the msi has no ProductName or ProductVersion; pass --check")
		}
		if versioned.MatchString(name) || strings.Contains(name, item.Version) {
			return fmt.Errorf("rules strict: the msi's ProductName %q has a version in it, so a registry check on it would match one release only; pass --check", name)
		}
		item.Check.Registry = catalog.RegCheck{Name: name, Version: ver}
	case "msix":
		if item.Check.Appx.Name == "" || item.Check.Appx.Version == "" {
			return errors.New("rules strict: an msix needs --check with appx name and version")
		}
		if hasUninst {
			return errors.New("rules strict: an msix takes no uninstaller")
		}
	}
	return nil
}

// cataloged reports whether an item in any catalog of repo has the installer
// location and hash. A repo that cannot be read has none.
func cataloged(repo, location, hash string) bool {
	set, err := admin.CollectCatalogs(repo)
	if err != nil {
		return false
	}
	for _, items := range set.Catalogs {
		for _, it := range items {
			if it.Installer.Location == location && it.Installer.Hash == hash {
				return true
			}
		}
	}
	return false
}

// reuseOrRefuse applies immutable_installers to p.files[i]: a file that
// exists with the bytes of its source is kept as it is, and one with other
// bytes is refused, whatever --force says.
func (p *importPlan) reuseOrRefuse(a *importArgs, i int) error {
	f := &p.files[i]
	if f.same {
		return nil
	}
	if _, err := os.Lstat(f.dest); err != nil {
		return nil //nolint:nilerr // a file not in the repo yet is to copy
	}
	same, err := sameBytes(f.src, f.dest, f.hash)
	if err != nil {
		return err
	}
	if same {
		f.same = true
		return nil
	}
	what, tmpl := "an installer", a.InstallerPath
	if i > 0 {
		what, tmpl = "an uninstaller script", cmp.Or(a.UninstallerScriptPath, defaultScriptTmpl)
	}
	msg := fmt.Sprintf("%s exists with other bytes, and immutable_installers never replaces %s", f.dest, what)
	if !strings.Contains(tmpl, "{version}") {
		msg += "; its path has no {version}, so every update is refused"
	}
	return errors.New(msg)
}

// gitFatStub is the first line of a git-fat stub: the sha1 and size of the
// file it stands for.
var gitFatStub = regexp.MustCompile(`^#\$# git-fat ([0-9a-f]{40}) +(\d+)\r?\n?$`)

// sameBytes reports whether dest holds the bytes of src, whose sha256 is
// hash, or is a git-fat stub whose sha1 and size are src's. A clone without
// the fat filter holds stubs; those are compared by streaming src's sha1, and
// any other dest by streaming its sha256, so no file is read whole.
func sameBytes(src, dest, hash string) (bool, error) {
	f, err := os.Open(dest)
	if err != nil {
		return false, err
	}
	head := make([]byte, 256)
	n, err := io.ReadFull(f, head)
	_ = f.Close()
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return false, err
	}
	// Only a file shorter than the buffer can be a stub; any other is hashed.
	if m := gitFatStub.FindSubmatch(head[:n]); n < len(head) && m != nil {
		in, openErr := os.Open(src)
		if openErr != nil {
			return false, openErr
		}
		defer func() { _ = in.Close() }()
		sum := sha1.New() //nolint:gosec // names a git-fat object; not used for security
		size, copyErr := io.Copy(sum, in)
		return copyErr == nil && fmt.Sprintf("%x", sum.Sum(nil)) == string(m[1]) && strconv.FormatInt(size, 10) == string(m[2]), copyErr
	}
	got, err := copyHashed(dest, "", true)
	return got == hash, err
}

// written is a file apply copied; aside is where the file it replaced waits,
// or "" for a new one.
type written struct{ dest, aside string }

// finish keeps the copy and drops the replaced file, or the reverse.
func (w written) finish(keep bool) {
	if keep {
		if w.aside != "" {
			_ = os.Remove(w.aside)
		}
		return
	}
	_ = os.Remove(w.dest)
	if w.aside != "" {
		_ = os.Rename(w.aside, w.dest)
	}
}

// apply writes the plan. With validate it then runs the makecatalogs -check
// on the repo. Any failure removes the files it copied, puts back the ones
// --force replaced and puts the item file back as it was, or removes it. A
// directory it created stays.
func (p *importPlan) apply(validate bool) (err error) {
	prev, readErr := os.ReadFile(p.infoPath)
	if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	var copied []written
	defer func() {
		for _, c := range copied {
			c.finish(err == nil)
		}
		if err == nil {
			return
		}
		if readErr == nil {
			_ = os.WriteFile(p.infoPath, prev, 0o644) //nolint:gosec // the file exists, so it keeps its mode
		} else {
			_ = os.Remove(p.infoPath)
		}
	}()
	for _, f := range p.files {
		if f.same {
			continue
		}
		w := written{dest: f.dest}
		if _, statErr := os.Lstat(f.dest); statErr == nil {
			w.aside = f.dest + ".import-old"
			if err = os.Rename(f.dest, w.aside); err != nil {
				return err
			}
		}
		copied = append(copied, w)
		if _, err = copyHashed(f.src, f.dest, false); err != nil {
			return err
		}
	}
	if err = os.MkdirAll(filepath.Dir(p.infoPath), 0o755); err != nil {
		return err
	}
	if err = os.WriteFile(p.infoPath, p.data, 0o644); err != nil || !validate {
		return err
	}
	var problems bytes.Buffer
	if compileCatalogs(p.repo, p.repo, true, io.Discard, &problems, &problems) != 0 {
		return fmt.Errorf("the repo fails makecatalogs -check, so nothing was kept:\n%s", strings.TrimSpace(problems.String()))
	}
	return nil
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
// The flags of the same names fill it in too.
type importConfig struct {
	Immutable             bool   `yaml:"immutable_installers"`
	ItemPath              string `yaml:"item_path"`
	InstallerPath         string `yaml:"installer_path"`
	UninstallerScriptPath string `yaml:"uninstaller_script_path"`
	Validate              bool   `yaml:"validate"`
	Rules                 string `yaml:"rules"`
}

// defaultScriptTmpl is where --uninstaller-script copies the script.
const defaultScriptTmpl = "packages/{name}/{name}-{version}-uninstall.ps1"

// decodeStrict decodes YAML or JSON into v, refusing a key v does not have.
// Empty input leaves v as it is.
func decodeStrict(body []byte, v any) error {
	dec := yaml.NewDecoder(bytes.NewReader(body))
	dec.KnownFields(true)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	return nil
}

// readBlock decodes the check or uninstaller block in the file at name.
func readBlock(name string, v any) error {
	body, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if err = decodeStrict(body, v); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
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
	if err = decodeStrict(body, &cfg); err != nil {
		return importConfig{}, fmt.Errorf("import.yaml: %w", err)
	}
	return cfg, nil
}

// applyImportConfig fills the options the command line left unset (set names
// the flags it set) in opts from the repo's import.yaml. A location prefix on
// the command line also stands in for the file's installer_path.
func applyImportConfig(set map[string]bool, repo string, opts *importConfig) error {
	cfg, err := readImportConfig(repo)
	if err != nil {
		return err
	}
	if !set["item-path"] {
		opts.ItemPath = cfg.ItemPath
	}
	if !set["installer-path"] && !set["location-prefix"] {
		opts.InstallerPath = cfg.InstallerPath
	}
	if !set["immutable-installers"] {
		opts.Immutable = cfg.Immutable
	}
	if !set["validate"] {
		opts.Validate = cfg.Validate
	}
	if !set["rules"] {
		opts.Rules = cfg.Rules
	}
	if !set["uninstaller-script-path"] {
		opts.UninstallerScriptPath = cfg.UninstallerScriptPath
	}
	return nil
}

// itemFragmentKeys are the item fields --item may set.
var itemFragmentKeys = []string{
	"display_name", "description", "developer", "category", "icon_name",
	"dependencies", "blocking_apps", "restart_action", "preinstall_script", "postinstall_script",
}

// readFragment reads the --item file: YAML or JSON holding only
// itemFragmentKeys. The keys are checked on the node first so that the error
// names the offending key, not just a decode failure.
func readFragment(name string) (catalog.Item, error) {
	var item catalog.Item
	body, err := os.ReadFile(name)
	if err != nil {
		return item, err
	}
	var doc yaml.Node
	if err = yaml.Unmarshal(body, &doc); err != nil {
		return item, fmt.Errorf("%s: %w", name, err)
	}
	if doc.Kind == 0 {
		return item, nil
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return item, fmt.Errorf("%s: must be a mapping of item fields", name)
	}
	for i := 0; i < len(root.Content); i += 2 {
		if k := root.Content[i].Value; !slices.Contains(itemFragmentKeys, k) {
			return item, fmt.Errorf("%s: %q cannot be set by --item; it may hold only %s", name, k, strings.Join(itemFragmentKeys, ", "))
		}
	}
	if err = root.Decode(&item); err != nil {
		return item, fmt.Errorf("%s: %w", name, err)
	}
	return item, nil
}

// applyItemContent sets the item's fragment and check from their files.
// Precedence is nuspec, then fragment, then the options, so an explicit
// --display-name still wins.
func applyItemContent(info *admin.PackageInfo, itemFile, checkFile, displayName string) error {
	if itemFile != "" {
		frag, err := readFragment(itemFile)
		if err != nil {
			return err
		}
		dst := &info.Item
		for _, f := range []struct {
			dst *string
			src string
		}{
			{&dst.DisplayName, frag.DisplayName},
			{&dst.Description, frag.Description},
			{&dst.Developer, frag.Developer},
			{&dst.Category, frag.Category},
			{&dst.IconName, frag.IconName},
			{&dst.RestartAction, frag.RestartAction},
			{&dst.PreScript, frag.PreScript},
			{&dst.PostScript, frag.PostScript},
		} {
			if f.src != "" {
				*f.dst = f.src
			}
		}
		if frag.Dependencies != nil {
			dst.Dependencies = frag.Dependencies
		}
		if frag.BlockingApps != nil {
			dst.BlockingApps = frag.BlockingApps
		}
	}
	if displayName != "" {
		info.Item.DisplayName = displayName
	}
	if checkFile != "" {
		return readBlock(checkFile, &info.Item.Check)
	}
	return nil
}

// stringList is a repeatable string flag.
type stringList []string

func (l *stringList) String() string { return strings.Join(*l, ",") }

func (l *stringList) Set(v string) error {
	*l = append(*l, v)
	return nil
}

// intList is a repeatable integer flag.
type intList []int

func (l *intList) String() string { return fmt.Sprint([]int(*l)) }

func (l *intList) Set(v string) error {
	n, err := strconv.Atoi(v)
	if err != nil {
		return err
	}
	*l = append(*l, n)
	return nil
}

// templateSafe is what a name or version may hold once a template puts it in
// a path. 5.10.0 takes any name CheckSegment does, so only a template needs it.
var templateSafe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// renderPaths expands the path templates that are set, and the uninstaller
// script's when script is; the other paths keep their defaults. It returns
// the script path ("" without a script), the installer location and the item
// path, which must be a .yaml file under packages-info.
func renderPaths(info admin.PackageInfo, src, script string, opts importConfig, location, itemRel string) (string, string, string, error) {
	for what, v := range map[string]string{"item name": info.ItemName, "version": info.Item.Version, "catalog": info.Catalog} {
		if !templateSafe.MatchString(v) {
			return "", "", "", fmt.Errorf("%s %q may hold only letters, digits, . _ and - in a path template", what, v)
		}
	}
	render := func(tmpl, file string) (string, error) {
		r := strings.NewReplacer("{name}", info.ItemName, "{version}", info.Item.Version, "{catalog}", info.Catalog,
			"{ext}", filepath.Ext(file), "{basename}", filepath.Base(file))
		out := r.Replace(tmpl)
		if strings.ContainsAny(out, "{}") {
			return "", fmt.Errorf("path template %q has an unknown {placeholder}", tmpl)
		}
		return out, checkRepoPath(out)
	}
	var scriptRel string
	var err error
	if opts.InstallerPath != "" {
		if location, err = render(opts.InstallerPath, src); err != nil {
			return "", "", "", err
		}
	}
	if opts.ItemPath != "" {
		if itemRel, err = render(opts.ItemPath, src); err != nil {
			return "", "", "", err
		}
		if !strings.HasPrefix(itemRel, "packages-info/") || !strings.HasSuffix(itemRel, ".yaml") {
			return "", "", "", fmt.Errorf("item path %q must be a .yaml file under packages-info/", itemRel)
		}
	}
	if script != "" {
		tmpl := cmp.Or(opts.UninstallerScriptPath, defaultScriptTmpl)
		if scriptRel, err = render(tmpl, script); err != nil {
			return "", "", "", err
		}
	}
	return scriptRel, location, itemRel, nil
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
