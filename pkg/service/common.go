package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/hurricanehrndz/sofcat/pkg/branding"
	"github.com/hurricanehrndz/sofcat/pkg/catalog"
	"github.com/hurricanehrndz/sofcat/pkg/conditions"
	"github.com/hurricanehrndz/sofcat/pkg/config"
	"github.com/hurricanehrndz/sofcat/pkg/download"
	"github.com/hurricanehrndz/sofcat/pkg/facts"
	"github.com/hurricanehrndz/sofcat/pkg/installer"
	"github.com/hurricanehrndz/sofcat/pkg/manifest"
	"github.com/hurricanehrndz/sofcat/pkg/placement"
	"github.com/hurricanehrndz/sofcat/pkg/process"
	"github.com/hurricanehrndz/sofcat/pkg/report"
	"github.com/hurricanehrndz/sofcat/pkg/status"
)

var (
	manifestGet   = manifest.Get
	catalogGet    = manifest.GetCatalogs
	placementsGet = manifest.GetPlacements
	// newZipInstaller builds the installer whose receipts give zip items'
	// status; tests swap in one with temporary write roots.
	newZipInstaller = installer.NewMachineZip
)

type Command struct {
	Action string   `json:"action"`
	Items  []string `json:"items,omitempty"`
	// Placement is the one placement an InstallItem or RemoveItem is for, "" for
	// every one.
	Placement string `json:"placement,omitempty"`

	progress installer.ProgressFn
	// cancels is the service's withdrawal bookkeeping, set by the service for
	// every command it executes; nil from the command line.
	cancels *installer.Cancels
	// requestedBy maps the item of the mutation a run carries out to the user
	// who asked for it, for the inventory. Only on an actionRun.
	requestedBy map[string]string
	// caller is who sent an InstallItem or RemoveItem, as authorization sees
	// them: the zero peer when unresolved.
	caller peer
}

type CommandResponse struct {
	Status        string                `json:"status"`
	Message       string                `json:"message,omitempty"`
	Items         []string              `json:"items,omitempty"`
	OptionalItems []OptionalInstallItem `json:"optionalItems,omitempty"`
	OperationID   string                `json:"operationId,omitempty"`
	RequestedBy   string                `json:"requestedBy,omitempty"`
	Branding      *branding.Branding    `json:"branding,omitempty"`

	// UserPlan is ListUserPlacements' plan.
	UserPlan *UserPlacements `json:"userPlan,omitempty"`

	// displayName is the catalog display name InstallItem resolved while
	// authorizing, for the operation's first record. Unexported like report.
	displayName string

	// prior is the self-serve selection an InstallItem or RemoveItem replaced and
	// requested the one it set; CancelOperation reverts from one to the other.
	prior, requested selection

	// report carries the managed run's per-run report from an actionRun back to
	// the caller so scheduleRunAfterMutation can emit an honest terminal event
	// (R10). Unexported so it is skipped by JSON and never reaches a client.
	report *report.Report
}

const (
	actionRun                   = "run"
	actionGetServiceInfo        = "GetServiceInfo"
	actionListOptionalInstalls  = "ListOptionalInstalls"
	actionGetBranding           = "GetBranding"
	actionGetItemIcon           = "GetItemIcon"
	actionInstallItem           = "InstallItem"
	actionRemoveItem            = "RemoveItem"
	actionStreamOperationStatus = "StreamOperationStatus"
	actionCancelOperation       = "CancelOperation"
	actionListUserPlacements    = "ListUserPlacements"
	actionReportUserPlacements  = "ReportUserPlacements"
)

func canonicalizeAction(action string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(action)) {
	case strings.ToLower(actionRun):
		return actionRun, true
	case strings.ToLower(actionGetServiceInfo):
		return actionGetServiceInfo, true
	case strings.ToLower(actionListOptionalInstalls):
		return actionListOptionalInstalls, true
	case strings.ToLower(actionGetBranding):
		return actionGetBranding, true
	case strings.ToLower(actionGetItemIcon):
		return actionGetItemIcon, true
	case strings.ToLower(actionInstallItem):
		return actionInstallItem, true
	case strings.ToLower(actionRemoveItem):
		return actionRemoveItem, true
	case strings.ToLower(actionStreamOperationStatus):
		return actionStreamOperationStatus, true
	case strings.ToLower(actionListUserPlacements):
		return actionListUserPlacements, true
	case strings.ToLower(actionReportUserPlacements):
		return actionReportUserPlacements, true
	case strings.ToLower(actionCancelOperation):
		return actionCancelOperation, true
	default:
		return "", false
	}
}

func parseCommandSpec(spec string) (Command, error) {
	var cmd Command
	spec = strings.TrimSpace(spec)
	if spec == "" {
		return cmd, errors.New("service command cannot be empty")
	}

	parts := strings.SplitN(spec, ":", 2)
	canonicalAction, ok := canonicalizeAction(parts[0])
	if !ok {
		return cmd, fmt.Errorf("unsupported service action %q", strings.TrimSpace(parts[0]))
	}
	cmd.Action = canonicalAction
	if len(parts) == 2 {
		items := strings.Split(parts[1], ",")
		for _, item := range items {
			item = strings.TrimSpace(item)
			if item != "" {
				cmd.Items = append(cmd.Items, item)
			}
		}
	}
	// InstallItem:itemName:placement names one placement.
	if (cmd.Action == actionInstallItem || cmd.Action == actionRemoveItem) && len(cmd.Items) == 1 {
		name, placement, _ := strings.Cut(cmd.Items[0], ":")
		cmd.Items[0], cmd.Placement = strings.TrimSpace(name), strings.TrimSpace(placement)
		if cmd.Items[0] == "" {
			cmd.Items = nil
		}
	}
	return cmd, validateCommand(cmd)
}

func validateCommand(cmd Command) error {
	canonicalAction, ok := canonicalizeAction(cmd.Action)
	if !ok {
		return fmt.Errorf("unsupported service action %q", cmd.Action)
	}
	cmd.Action = canonicalAction

	switch cmd.Action {
	case actionRun:
		if len(cmd.Items) != 0 {
			return errors.New("run action does not support items")
		}
	case actionGetServiceInfo, actionListOptionalInstalls, actionGetBranding, actionListUserPlacements:
		if len(cmd.Items) != 0 {
			return fmt.Errorf("%s action does not support items", cmd.Action)
		}
	case actionReportUserPlacements:
		// item,placement,outcome[,error]: one result, for testing the method.
		if len(cmd.Items) != 3 && len(cmd.Items) != 4 {
			return fmt.Errorf("%s action requires item,placement,outcome[,error]", cmd.Action)
		}
	case actionGetItemIcon, actionInstallItem, actionRemoveItem, actionStreamOperationStatus, actionCancelOperation:
		if len(cmd.Items) != 1 {
			return fmt.Errorf("%s action requires exactly one argument", cmd.Action)
		}
	default:
		return fmt.Errorf("unsupported service action %q", cmd.Action)
	}

	return nil
}

func SendCommand(cfg config.Configuration, spec string) (CommandResponse, error) {
	cmd, err := parseCommandSpec(spec)
	if err != nil {
		return CommandResponse{}, err
	}

	client := NewClient(cfg.ServicePipeName)
	ctx := context.Background()
	switch cmd.Action {
	case actionRun:
		result, err := client.Run(ctx)
		if err != nil {
			return CommandResponse{}, err
		}
		return runResponse(result)
	case actionGetServiceInfo:
		info, err := client.GetServiceInfo(ctx)
		if err != nil {
			return CommandResponse{}, err
		}
		line, err := json.Marshal(info)
		if err != nil {
			return CommandResponse{}, fmt.Errorf("failed to encode service info: %w", err)
		}
		return CommandResponse{Status: "ok", Items: []string{string(line)}}, nil
	case actionListOptionalInstalls:
		items, err := client.ListOptionalInstalls(ctx)
		if err != nil {
			return CommandResponse{}, err
		}
		resp := CommandResponse{Status: "ok", OptionalItems: items, Items: make([]string, 0, len(items))}
		for _, item := range items {
			line, err := json.Marshal(item)
			if err != nil {
				return CommandResponse{}, fmt.Errorf("failed to encode optional item %q: %w", item.ItemName, err)
			}
			resp.Items = append(resp.Items, string(line))
		}
		return resp, nil
	case actionGetBranding:
		b, err := client.GetBranding(ctx)
		if err != nil {
			return CommandResponse{}, err
		}
		line, err := brandingSummary(b)
		if err != nil {
			return CommandResponse{}, err
		}
		return CommandResponse{Status: "ok", Branding: &b, Items: []string{line}}, nil
	case actionGetItemIcon:
		return sendGetItemIcon(ctx, client, cmd.Items[0])
	case actionInstallItem:
		accepted, err := client.InstallItem(ctx, cmd.Items[0], cmd.Placement)
		if err != nil {
			return CommandResponse{}, err
		}
		return CommandResponse{Status: "ok", OperationID: accepted.OperationID, RequestedBy: accepted.RequestedBy}, nil
	case actionRemoveItem:
		accepted, err := client.RemoveItem(ctx, cmd.Items[0], cmd.Placement)
		if err != nil {
			return CommandResponse{}, err
		}
		return CommandResponse{Status: "ok", OperationID: accepted.OperationID, RequestedBy: accepted.RequestedBy}, nil
	case actionStreamOperationStatus:
		resp := CommandResponse{Status: "ok", Message: "StreamOperationStatus acknowledged by service"}
		err := client.StreamOperationStatus(ctx, cmd.Items[0], func(status OperationStatus) error {
			line, err := json.Marshal(status)
			if err != nil {
				return fmt.Errorf("failed to encode operation event: %w", err)
			}
			resp.Items = append(resp.Items, string(line))
			return nil
		})
		return resp, err
	case actionCancelOperation:
		if err := client.CancelOperation(ctx, cmd.Items[0]); err != nil {
			return CommandResponse{}, err
		}
		return CommandResponse{Status: "ok", OperationID: cmd.Items[0], Message: "operation canceled"}, nil
	case actionListUserPlacements, actionReportUserPlacements:
		return sendUserPlacementCommand(ctx, client, cmd)
	default:
		return CommandResponse{}, fmt.Errorf("unsupported service action %q", cmd.Action)
	}
}

// runResponse is `-S run`'s output, a "failed: " or "deferred: " line per
// item, and its error when the run failed or any item did, so the command
// exits non-zero.
func runResponse(result RunResult) (CommandResponse, error) {
	resp := CommandResponse{Status: "ok", Message: "managed run completed"}
	for _, name := range result.FailedItems {
		resp.Items = append(resp.Items, "failed: "+name)
	}
	for _, name := range result.DeferredItems {
		resp.Items = append(resp.Items, "deferred: "+name)
	}
	switch {
	case result.ErrorCode == "canceled":
		return resp, errors.New("the service stopped before the managed run ended")
	case !result.Completed:
		return resp, errors.New("managed run failed; see the SofCat service log")
	case len(result.FailedItems) > 0:
		return resp, fmt.Errorf("managed run completed with %d failed item(s)", len(result.FailedItems))
	}
	return resp, nil
}

// sendGetItemIcon is `-S GetItemIcon:iconName`. Its one output line has the
// image's type and decoded size in place of the image, which is of no use on
// a terminal.
func sendGetItemIcon(ctx context.Context, client *Client, iconName string) (CommandResponse, error) {
	icon, err := client.GetItemIcon(ctx, iconName)
	if err != nil {
		return CommandResponse{}, err
	}
	data, err := base64.StdEncoding.DecodeString(icon.Base64)
	if err != nil {
		return CommandResponse{}, fmt.Errorf("failed to decode icon: %w", err)
	}
	line, err := json.Marshal(struct {
		IconName string `json:"iconName"`
		Mime     string `json:"mime"`
		Bytes    int    `json:"bytes"`
	}{iconName, icon.Mime, len(data)})
	if err != nil {
		return CommandResponse{}, fmt.Errorf("failed to encode icon summary: %w", err)
	}
	return CommandResponse{Status: "ok", Items: []string{string(line)}}, nil
}

// brandingSummary is the one `-S GetBranding` output line: the payload with
// logoBase64 and backgroundBase64 swapped for the images' decoded sizes, so a
// console stays readable.
func brandingSummary(b branding.Branding) (string, error) {
	logo, err := base64.StdEncoding.DecodeString(b.LogoBase64)
	if err != nil {
		return "", fmt.Errorf("failed to decode branding logo: %w", err)
	}
	background, err := base64.StdEncoding.DecodeString(b.BackgroundBase64)
	if err != nil {
		return "", fmt.Errorf("failed to decode branding background image: %w", err)
	}
	line, err := json.Marshal(struct {
		Title                string   `json:"title"`
		Tagline              string   `json:"tagline"`
		HelpURL              string   `json:"helpUrl"`
		HelpLabel            string   `json:"helpLabel"`
		LinkPlacement        string   `json:"linkPlacement"`
		LinkPosition         string   `json:"linkPosition"`
		Accent               string   `json:"accent"`
		LogoMime             string   `json:"logoMime"`
		LogoBytes            int      `json:"logoBytes"`
		BackgroundMime       string   `json:"backgroundMime"`
		BackgroundBytes      int      `json:"backgroundBytes"`
		BackgroundText       string   `json:"backgroundText"`
		ListHeading          string   `json:"listHeading"`
		AppliesToFilterLabel string   `json:"appliesToFilterLabel"`
		TitleSize            string   `json:"titleSize"`
		TaglineSize          string   `json:"taglineSize"`
		ContentWidth         string   `json:"contentWidth"`
		FilterPlacement      string   `json:"filterPlacement"`
		NavPlacement         string   `json:"navPlacement"`
		CategoryFilter       string   `json:"categoryFilter"`
		AppBarBrand          string   `json:"appBarBrand"`
		BannerStyle          string   `json:"bannerStyle"`
		BannerAlign          string   `json:"bannerAlign"`
		BannerHeight         string   `json:"bannerHeight"`
		ItemView             string   `json:"itemView"`
		Scrollbar            string   `json:"scrollbar"`
		Home                 string   `json:"home"`
		Progress             string   `json:"progress"`
		RefreshSeconds       int      `json:"refreshIntervalSeconds"`
		Sections             []string `json:"sections,omitempty"`
	}{b.Title, b.Tagline, b.HelpURL, b.HelpLabel, b.LinkPlacement, b.LinkPosition, b.Accent, b.LogoMime, len(logo), b.BackgroundMime, len(background), b.BackgroundText, b.ListHeading, b.AppliesToFilterLabel, b.TitleSize, b.TaglineSize, b.ContentWidth, b.FilterPlacement, b.NavPlacement, b.CategoryFilter, b.AppBarBrand, b.BannerStyle, b.BannerAlign, b.BannerHeight, b.ItemView, b.Scrollbar, b.Home, b.Progress, b.RefreshIntervalSeconds, b.Sections})
	return string(line), err
}

func serviceInstallArgs(configPath string) []string {
	return []string{"-c", configPath, "-service"}
}

func executeCommand(cfg config.Configuration, cmd Command, managedRun func(config.Configuration, installer.ProgressFn, *installer.Cancels) (*report.Report, error)) (CommandResponse, error) {
	switch cmd.Action {
	case actionRun:
		defer cmd.cancels.EndRun()
		cfg.RequestedBy = cmd.requestedBy
		rep, err := managedRun(cfg, cmd.progress, cmd.cancels)
		return CommandResponse{Status: "ok", report: rep}, err
	case actionInstallItem:
		displayName, prior, requested, err := addServiceManagedInstall(cfg, cmd.caller, cmd.Items[0], cmd.Placement)
		if err != nil {
			return CommandResponse{}, err
		}
		// A new request starts the item's cancel bookkeeping afresh.
		cmd.cancels.Reset(cmd.Items[0])
		operationID := newOperationID()
		return CommandResponse{Status: "ok", OperationID: operationID, displayName: displayName, prior: prior, requested: requested}, nil
	case actionRemoveItem:
		prior, requested, err := removeServiceManagedInstall(cfg, cmd.caller, cmd.Items[0], cmd.Placement)
		if err != nil {
			return CommandResponse{}, err
		}
		cmd.cancels.Reset(cmd.Items[0])
		operationID := newOperationID()
		return CommandResponse{Status: "ok", OperationID: operationID, prior: prior, requested: requested}, nil
	case actionListOptionalInstalls:
		items, err := getOptionalItems(cfg, cmd.caller)
		if err != nil {
			return CommandResponse{}, err
		}
		names := make([]string, 0, len(items))
		for _, it := range items {
			names = append(names, it.ItemName)
		}
		return CommandResponse{Status: "ok", Items: names, OptionalItems: items}, nil
	case actionGetBranding:
		b := branding.Resolve(cfg.Branding)
		return CommandResponse{Status: "ok", Branding: &b}, nil
	case actionListUserPlacements:
		plan, err := LoadUserPlan(cfg.AppDataPath)
		if err != nil {
			return CommandResponse{}, err
		}
		return CommandResponse{Status: "ok", UserPlan: &plan}, nil
	default:
		return CommandResponse{}, fmt.Errorf("unsupported service action %q", cmd.Action)
	}
}

func serviceLocalManifestPath(cfg config.Configuration) string {
	return manifest.SelfServePath(cfg.AppDataPath)
}

// selection is where one item sits in the self-serve manifest. InstallItem and
// RemoveItem each set an item's selection outright, so the exact inverse of
// either is to set back the selection it replaced.
type selection struct {
	install   bool // listed in managed_installs
	uninstall bool // listed in managed_uninstalls
	// selectedBy is the item's selected_by entry, "" when none is recorded.
	selectedBy string
	// placements is the item's placement_selections entry, sorted: the only
	// placements a selected zip item goes to. Nil is every placement.
	placements []string
}

func (s selection) equal(o selection) bool {
	return s.install == o.install && s.uninstall == o.uninstall && s.selectedBy == o.selectedBy && slices.Equal(s.placements, o.placements)
}

var (
	// Selecting an item also drops a pending removal; Munki keeps
	// managed_installs and managed_uninstalls disjoint.
	selectedForInstall = selection{install: true}
	// Deselecting drives a real removal: the item is queued in
	// managed_uninstalls so the next run uninstalls it (R3).
	selectedForRemoval = selection{uninstall: true}
)

// request is an InstallItem or RemoveItem as setSelection checks and applies
// it: who asked and, for one placement of a zip item, which.
type request struct {
	caller peer
	// placement is the placement asked for, "" for every one; placements is
	// every placement the item has on this OS, which it is one of.
	placement  string
	placements []string
}

// next is the selection req for want sets on an item whose selection is s.
// Selecting keeps the recorded selector, or records the caller when there is
// none. A removal records its remover, who then owns the pending removal
// (R32a); an unresolved remover, who can only remove an unowned item, records
// nobody. A request for one placement adds it to, or takes it from, the item's
// placements (forPlacement).
func (s selection) next(want selection, req request) selection {
	want = s.forPlacement(want, req)
	want.selectedBy = s.selectedBy
	switch {
	case want.uninstall && req.caller.ID != "":
		want.selectedBy = req.caller.ID
	case want.install && want.selectedBy == "":
		want.selectedBy = req.caller.ID
	}
	return want
}

// forPlacement is want, a selection for every placement, narrowed to what
// req's one placement asks of an item whose selection is s. An install adds
// the placement to the item's placements, or starts them with it when the
// item is not selected; an item selected everywhere stays so. A removal takes
// it from them (from every placement when the item has none recorded) and
// leaves the item selected for the rest, or is a full removal when none is
// left or the item is not selected. Placements that cover every one the item
// has are cleared, which is every placement.
func (s selection) forPlacement(want selection, req request) selection {
	if req.placement == "" {
		return want
	}
	var subset []string
	switch {
	case want.install:
		if s.install && s.placements == nil {
			return want
		}
		if s.install {
			subset = slices.Clone(s.placements)
		}
		if !slices.Contains(subset, req.placement) {
			subset = append(subset, req.placement)
		}
	case want.uninstall:
		if !s.install {
			return want
		}
		subset = slices.DeleteFunc(slices.Clone(s.effective(req.placements)), func(p string) bool {
			return p == req.placement || !slices.Contains(req.placements, p)
		})
		if len(subset) == 0 {
			return want
		}
		want = selectedForInstall
	}
	if !slices.ContainsFunc(req.placements, func(p string) bool { return !slices.Contains(subset, p) }) {
		return want
	}
	slices.Sort(subset)
	want.placements = subset
	return want
}

// effective is the placements s sends the item to, of all.
func (s selection) effective(all []string) []string {
	if s.placements == nil {
		return all
	}
	return s.placements
}

// narrows reports whether want takes from a selected item any placement s
// sends it to, of all: a removal for authorization.
func (s selection) narrows(want selection, all []string) bool {
	if !s.install || !want.install {
		return false
	}
	kept := want.effective(all)
	return slices.ContainsFunc(s.effective(all), func(p string) bool { return !slices.Contains(kept, p) })
}

// authorized reports whether caller may undo what owner asked for: owner
// itself or an administrator, or anyone when no owner is recorded. An
// unresolved caller has no ID, so it matches no owner (R32).
func authorized(owner string, caller peer) bool {
	return owner == "" || caller.Admin || caller.ID != "" && caller.ID == owner
}

// setSelection sets name's selection in the self-serve manifest and returns
// the selection it replaced and the one it set. Both lists stay deduplicated
// and sorted.
//
// With a request it is that request, checked and recorded under the file's
// lock: a removal, one that takes a placement from a selected item, or an
// install that would undo a pending removal, is refused with errNotAuthorized
// unless the caller is the item's selector or an administrator (R32, R32a),
// and the selection is what next says: a removal's selector is its remover.
// Without one it sets want as given, selector and placements included: a
// cancel putting back a selection the service already authorized.
func setSelection(cfg config.Configuration, name string, want selection, req *request) (prior, set selection, err error) {
	var refused error
	err = manifest.UpdateSelfServe(serviceLocalManifestPath(cfg), func(entry *manifest.Item) bool {
		prior = selection{
			install:    slices.Contains(entry.Installs, name),
			uninstall:  slices.Contains(entry.Uninstalls, name),
			selectedBy: entry.SelectedBy[name],
			placements: entry.PlacementSelections[name],
		}
		if req != nil {
			want = prior.next(want, *req)
			if (want.uninstall || prior.uninstall || prior.narrows(want, req.placements)) && !authorized(prior.selectedBy, req.caller) {
				refused = fmt.Errorf("%w: %q", errNotAuthorized, name)
				return false
			}
		}
		entry.Installs = setMember(entry.Installs, name, want.install)
		entry.Uninstalls = setMember(entry.Uninstalls, name, want.uninstall)
		if want.selectedBy == "" {
			delete(entry.SelectedBy, name)
		} else {
			if entry.SelectedBy == nil {
				entry.SelectedBy = make(map[string]string)
			}
			entry.SelectedBy[name] = want.selectedBy
		}
		if want.placements == nil {
			delete(entry.PlacementSelections, name)
		} else {
			if entry.PlacementSelections == nil {
				entry.PlacementSelections = make(map[string][]string)
			}
			entry.PlacementSelections[name] = want.placements
		}
		return !prior.equal(want)
	})
	if err == nil {
		err = refused
	}
	return prior, want, err
}

func setMember(list []string, name string, member bool) []string {
	if !member {
		return slices.DeleteFunc(list, func(existing string) bool { return existing == name })
	}
	if slices.Contains(list, name) {
		return list
	}
	list = append(list, name)
	slices.Sort(list)
	return list
}

// checkPlacement refuses a request for placement unless it is one of
// placements, every placement the item has on this OS (none for an item that
// is not a zip item). "" is every placement and always passes.
func checkPlacement(name, placement string, placements []string) error {
	if placement != "" && !slices.Contains(placements, placement) {
		return fmt.Errorf("%w: %q has no placement %q on this device", errInvalidPlacement, name, placement)
	}
	return nil
}

// addServiceManagedInstall selects name for install, in placement only when
// one is named. It returns name's catalog display name, which the
// authorization lookup has already resolved, and the selection it replaced and
// the one it set. caller is who asked, for setSelection.
func addServiceManagedInstall(cfg config.Configuration, caller peer, name, placement string) (string, selection, selection, error) {
	// Authorize the requested name against the currently available optional
	// installs before writing anything (R3). An unknown name is rejected and the
	// file is left untouched; the service answers item_not_available.
	available, err := getOptionalItems(cfg, peer{})
	if err != nil {
		return "", selection{}, selection{}, err
	}
	i := slices.IndexFunc(available, func(it OptionalInstallItem) bool { return it.ItemName == name })
	if i < 0 {
		return "", selection{}, selection{}, fmt.Errorf("%w: %q", errItemNotAvailable, name)
	}
	if err = checkPlacement(name, placement, available[i].placementNames); err != nil {
		return "", selection{}, selection{}, err
	}
	prior, set, err := setSelection(cfg, name, selectedForInstall, &request{caller: caller, placement: placement, placements: available[i].placementNames})
	return available[i].DisplayName, prior, set, err
}

// removeServiceManagedInstall deselects name and queues its removal, or with a
// placement takes only that one from it, returning the selection it replaced
// and the one it set. Only a self-service item may be removed: one the admin
// manifests offer (optional_installs or default_installs) or one already in
// the self-serve lists, so a deselected item stays removable after it leaves
// the offer. An item an admin manifest requires (managed_installs) is never
// removable, even when it is also offered. Only its selector or an
// administrator may remove an item with a recorded selector (setSelection).
// A placement must be one the item is offered in now.
func removeServiceManagedInstall(cfg config.Configuration, caller peer, name, placement string) (selection, selection, error) {
	download.SetConfig(cfg)
	manifests, _, _, err := adminManifests(cfg)
	if err != nil {
		return selection{}, selection{}, err
	}
	if requiredItems(manifests)[name] {
		return selection{}, selection{}, fmt.Errorf("%w: %q is required by your organisation", errItemNotRemovable, name)
	}
	selfServe, err := loadServiceLocalManifest(cfg)
	if err != nil {
		return selection{}, selection{}, err
	}
	offered := slices.ContainsFunc(manifests, func(m manifest.Item) bool {
		return slices.Contains(m.OptionalInstalls, name) || slices.Contains(m.DefaultInstalls, name)
	})
	if !offered && !slices.Contains(selfServe.Installs, name) && !slices.Contains(selfServe.Uninstalls, name) {
		return selection{}, selection{}, fmt.Errorf("%w: %q is not a self-service item", errItemNotRemovable, name)
	}
	req := &request{caller: caller, placement: placement}
	if placement != "" {
		available, err := getOptionalItems(cfg, peer{})
		if err != nil {
			return selection{}, selection{}, err
		}
		if i := slices.IndexFunc(available, func(it OptionalInstallItem) bool { return it.ItemName == name }); i >= 0 {
			req.placements = available[i].placementNames
		}
		if err := checkPlacement(name, placement, req.placements); err != nil {
			return selection{}, selection{}, err
		}
	}
	return setSelection(cfg, name, selectedForRemoval, req)
}

// requiredItems is the set of names the admin manifests list in
// managed_installs.
func requiredItems(manifests []manifest.Item) map[string]bool {
	required := make(map[string]bool)
	for _, m := range manifests {
		for _, name := range m.Installs {
			required[name] = true
		}
	}
	return required
}

var (
	// errNotCancelable is cancelOperation's refusal, sent as operation_not_cancelable.
	errNotCancelable = errors.New("operation can no longer be canceled")
	// errItemNotAvailable refuses an installItem for an item not offered for
	// self-service, sent as item_not_available.
	errItemNotAvailable = errors.New("item is not available for self-service")
	// errItemNotRemovable refuses a removeItem for an item that is not a
	// self-service item or that an admin manifest requires, sent as
	// item_not_removable.
	errItemNotRemovable = errors.New("item cannot be removed through self-service")
	// errNotAuthorized refuses a caller who may not undo another user's
	// request (R32), sent as not_authorized.
	errNotAuthorized = errors.New("only the user who asked for this, or an administrator, can change it")
	// errInvalidPlacement refuses an installItem or removeItem for a placement
	// the item does not have on this device, sent as invalid_params.
	errInvalidPlacement = errors.New("invalid placement")
)

// withdrawItem is the item side of CancelOperation. It puts back the selection
// the operation's request replaced (prior), so no later run performs it, then
// withdraws the item from any run under way. If a run started acting on the
// item first, it restores the request's own selection and returns
// errNotCancelable.
func withdrawItem(cfg config.Configuration, cancels *installer.Cancels, name string, prior, requested selection) error {
	if _, _, err := setSelection(cfg, name, prior, nil); err != nil {
		return err
	}
	if cancels.Cancel(name) {
		return nil
	}
	if _, _, err := setSelection(cfg, name, requested, nil); err != nil {
		slog.Warn("unable to restore the self-service selection after a refused cancel", "item", name, "err", err)
	}
	return errNotCancelable
}

// adminManifests fetches the admin manifests and expands their
// conditional_items with manifest.Expand, as the managed run does, so the
// service offers and refuses exactly what a run would act on. It reuses the
// last run's admin condition facts: a list call should not run the scripts.
func adminManifests(cfg config.Configuration) (manifests []manifest.Item, newCatalogs []string, machineFacts conditions.Facts, err error) {
	manifests, newCatalogs, err = manifestGet(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	machineFacts = facts.Collect(facts.Dirs(cfg.AppDataPath), false)
	manifests, _ = manifest.Expand(manifests, machineFacts)
	return manifests, newCatalogs, machineFacts, nil
}

func loadServiceLocalManifest(cfg config.Configuration) (manifest.Item, error) {
	return manifest.LoadSelfServe(serviceLocalManifestPath(cfg))
}

// getOptionalItems builds the honest ListOptionalInstalls payload (R9): it
// fetches the admin manifests and catalogs, loads the self-serve manifest, and
// for every offered optional name resolves the catalog metadata and real
// install status. The list call must stand on its own, so it seeds download's
// config rather than relying on a prior run. caller is who asked: what their
// user agent last reported gives the status of user-scope zip items.
func getOptionalItems(cfg config.Configuration, caller peer) ([]OptionalInstallItem, error) {
	download.SetConfig(cfg)

	manifests, newCatalogs, machineFacts, err := adminManifests(cfg)
	if err != nil {
		return nil, err
	}
	if newCatalogs != nil {
		cfg.Catalogs = append(cfg.Catalogs, newCatalogs...)
	}

	catalogs, err := catalogGet(cfg)
	if err != nil {
		return nil, err
	}
	conditions.Apply(catalogs, machineFacts)

	// Zip items' status comes from receipts and placed trees, located through
	// the placement table, never from a check block. Every list call fetches it
	// (R6); a repository without one has an empty table.
	table, err := placementsGet(cfg)
	if err != nil {
		return nil, err
	}

	selfServe, err := manifest.LoadSelfServe(manifest.SelfServePath(cfg.AppDataPath))
	if err != nil {
		return nil, err
	}
	selected := sliceSet(selfServe.Installs)
	pendingRemoval := sliceSet(selfServe.Uninstalls)
	required := requiredItems(manifests)

	// Union of offered optional names, deduped and sorted for a stable payload.
	names := make([]string, 0)
	seen := make(map[string]bool)
	for _, m := range manifests {
		for _, name := range m.OptionalInstalls {
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			names = append(names, name)
		}
	}
	slices.Sort(names)

	// One shared checker so the registry snapshot amortizes across items.
	zip := newZipInstaller(cfg, table)
	zip.Facts = machineFacts
	// A selected item a user narrowed to some placements is judged there only.
	zip.Subsets = process.PlacementSubsets(selfServe, selfServe.Installs, func(name string) bool { return required[name] })
	reported := userPlacementStatusFor(cfg.AppDataPath, caller.ID)
	checker := &status.Checker{Zip: userZipInstalled(zip, reported), Nupkg: func(id string) (string, bool) { return installer.KeptNupkgVersion(cfg.NupkgPath, id) }}
	now := nowRFC3339UTC()

	items := make([]OptionalInstallItem, 0, len(names))
	for _, name := range names {
		item := OptionalInstallItem{
			ItemName:           name,
			DisplayName:        name,
			IsManaged:          selected[name],
			IsRequired:         required[name],
			Status:             "Unknown",
			StatusUpdatedAtUTC: now,
		}

		catItem, catName, ok, notInstallable := firstCatalogItem(name, catalogs, cfg.Catalogs)
		if notInstallable {
			// Not offered on this machine, so not listed, and installItem refuses it.
			slog.Debug("optional item not installable on this machine, not listed", "item", name)
			continue
		}
		if !ok {
			// No valid catalog item anywhere — still listed, status Unknown (R9).
			slog.Warn("optional item has no catalog entry", "item", name)
			items = append(items, item)
			continue
		}

		item.DisplayName = orDefault(catItem.DisplayName, name)
		item.Version = catItem.Version
		item.Catalog = catName
		item.Description = catItem.Description
		item.Category = catItem.Category
		item.Section = catItem.Section
		item.Developer = catItem.Developer
		item.IconName = catItem.IconName
		item.IconHash = cacheIcon(cfg, catItem)
		item.RestartAction = catItem.RestartAction
		item.ActionLabels, item.AppliesTo = table.Storefront(catItem, zip.Guard.GOOS)
		item.placementNames, item.Placements = optionalPlacements(catItem, table, zip, reported, item.IsManaged, pendingRemoval[name])

		// Script-only checks are not run on a list call (R9/OQ-C4): report Unknown.
		if catItem.Check.Script != "" &&
			len(catItem.Check.File) == 0 &&
			catItem.Check.Registry.Version == "" &&
			catItem.Check.Appx.Name == "" {
			items = append(items, item)
			continue
		}

		// CheckStatus(uninstall) reports true when the item is still installed.
		installed, checkErr := checker.CheckStatus(catItem, "uninstall", cfg.CachePath)
		if checkErr != nil {
			slog.Warn("unable to check optional item status", "item", name, "err", checkErr)
			items = append(items, item)
			continue
		}
		item.IsInstalled = installed
		switch {
		case installed && pendingRemoval[name]:
			item.Status = "WillBeRemoved"
		case installed:
			item.Status = "Installed"
		case item.IsManaged:
			item.Status = "WillBeInstalled"
		default:
			item.Status = "NotInstalled"
		}
		items = append(items, item)
	}
	rankFeatured(items, manifests)
	return items, nil
}

// rankFeatured sets each listed item's FeaturedRank from the expanded admin
// manifests' featured_items, read in manifest order: 1 for the first listed
// item named, 2 for the next, and so on. A repeated name keeps its first rank,
// and a name the list does not hold (not offered, or not installable here)
// takes no rank, so the ranks run 1..n without gaps.
func rankFeatured(items []OptionalInstallItem, manifests []manifest.Item) {
	index := make(map[string]int, len(items))
	for i, it := range items {
		index[it.ItemName] = i
	}
	rank := 0
	for _, m := range manifests {
		for _, name := range m.FeaturedItems {
			i, ok := index[name]
			if !ok || items[i].FeaturedRank != 0 {
				continue
			}
			rank++
			items[i].FeaturedRank = rank
		}
	}
}

// firstCatalogItem returns the first-catalog-wins catalog item for name and the
// name of the catalog it came from. Unlike process.firstItem it applies no
// installer-validity rules — the list is a display surface — except a zip-only
// build's (process.ZipOnlyReason), since that binary cannot install the item.
// catalogNames maps a catalog index (1-based, as manifest.GetCatalogs keys
// them) to its configured name. Occurrences this machine may not install
// (installable_condition) or a zip-only build rejects are passed over;
// notInstallable reports that name had only those.
func firstCatalogItem(name string, catalogs map[int]map[string]catalog.Item, catalogNames []string) (_ catalog.Item, _ string, ok, notInstallable bool) {
	indexes := make([]int, 0, len(catalogs))
	for k := range catalogs {
		indexes = append(indexes, k)
	}
	slices.Sort(indexes)
	for _, k := range indexes {
		if item, ok := catalogs[k][name]; ok {
			if reason := process.ZipOnlyReason(item); reason != "" {
				process.WarnZipOnly(name, reason)
				notInstallable = true
				continue
			}
			if item.NotInstallable != "" {
				notInstallable = true
				continue
			}
			catName := ""
			if idx := k - 1; idx >= 0 && idx < len(catalogNames) {
				catName = catalogNames[idx]
			}
			return item, catName, true, false
		}
	}
	return catalog.Item{}, "", false, notInstallable
}

func sliceSet(values []string) map[string]bool {
	set := make(map[string]bool, len(values))
	for _, v := range values {
		set[v] = true
	}
	return set
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// newOperationID returns 128 random bits, hex encoded. Any local user can
// stream or cancel an operation by its ID, so an ID must not be guessable,
// and two requests in the same clock tick must not share one.
func newOperationID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // crypto/rand.Read never returns an error
	return hex.EncodeToString(b[:])
}

// optionalPlacements returns the placements zip item has on this OS, in table
// order, and, for two or more, what the storefront shows of each. A
// placement's status follows the item's (getOptionalItems), with one more
// case: an installed placement that a selected item's subset left will be
// removed. A user-scope placement is installed when the caller's user agent
// last reported it placed. selected and pendingRemoval are the item's
// self-serve state.
func optionalPlacements(item catalog.Item, table placement.Table, zip *installer.ZipInstaller, reported map[string]map[string]userPlacementOutcome, selected, pendingRemoval bool) ([]string, []OptionalInstallPlacement) {
	if item.Installer.Type != "zip" {
		return nil, nil
	}
	goos := zip.Guard.GOOS
	var names []string
	for _, name := range table.Names() {
		if _, ok := item.Installer.Variants[name][goos]; ok {
			names = append(names, name)
		}
	}
	if len(names) < 2 {
		return names, nil
	}
	placements := make([]OptionalInstallPlacement, 0, len(names))
	for _, name := range names {
		spec := table.Placements[name]
		p := OptionalInstallPlacement{Name: name, Label: orDefault(strings.Join(spec.AppliesTo, ", "), name)}
		if spec.ScopeFor(goos) == placement.ScopeUser {
			p.IsInstalled = placedOutcomes[installer.Outcome(reported[item.Name][name].Outcome)]
		} else {
			p.IsInstalled = zip.PlacementInstalled(item.Name, name)
		}
		wanted := zip.Wants(item.Name, name)
		switch {
		case p.IsInstalled && (pendingRemoval || selected && !wanted):
			p.Status = "WillBeRemoved"
		case p.IsInstalled:
			p.Status = "Installed"
		case selected && wanted:
			p.Status = "WillBeInstalled"
		default:
			p.Status = "NotInstalled"
		}
		placements = append(placements, p)
	}
	return names, placements
}
