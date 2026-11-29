package main

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/hurricanehrndz/sofcat/pkg/branding"
	sofcatservice "github.com/hurricanehrndz/sofcat/pkg/service"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type fakeServiceClient struct {
	items       []sofcatservice.OptionalInstallItem
	branding    branding.Branding
	accepted    sofcatservice.AcceptedOperation
	listCalls   int
	installName string
	removeName  string
	placement   string
	streamID    string
	cancelID    string
	stream      func(context.Context, func(sofcatservice.OperationStatus) error) error
}

func (f *fakeServiceClient) ListOptionalInstalls(context.Context) ([]sofcatservice.OptionalInstallItem, error) {
	f.listCalls++
	return f.items, nil
}

func (f *fakeServiceClient) GetBranding(context.Context) (branding.Branding, error) {
	return f.branding, nil
}

func (f *fakeServiceClient) GetItemIcon(_ context.Context, iconName string) (sofcatservice.ItemIcon, error) {
	return sofcatservice.ItemIcon{Mime: "image/png", Base64: iconName}, nil
}

func (f *fakeServiceClient) InstallItem(_ context.Context, itemName, placement string) (sofcatservice.AcceptedOperation, error) {
	f.installName, f.placement = itemName, placement
	return f.accepted, nil
}

func (f *fakeServiceClient) RemoveItem(_ context.Context, itemName, placement string) (sofcatservice.AcceptedOperation, error) {
	f.removeName, f.placement = itemName, placement
	return f.accepted, nil
}

func (f *fakeServiceClient) StreamOperationStatus(ctx context.Context, operationID string, callback func(sofcatservice.OperationStatus) error) error {
	f.streamID = operationID
	return f.stream(ctx, callback)
}

func (f *fakeServiceClient) CancelOperation(_ context.Context, operationID string) error {
	f.cancelID = operationID
	return nil
}

func TestUIServiceValidationAndForwarding(t *testing.T) {
	client := &fakeServiceClient{
		items:    []sofcatservice.OptionalInstallItem{{ItemName: "demo", DisplayName: "Demo"}},
		accepted: sofcatservice.AcceptedOperation{OperationID: "op-1", Accepted: true},
		branding: branding.Branding{Title: "Acme"},
	}
	service := &UIService{client: client, logger: discardLogger(), ctx: context.Background()}

	if b, err := service.GetBranding(); err != nil || b.Title != "Acme" {
		t.Fatalf("branding forwarding failed: %#v %v", b, err)
	}

	if icon, err := service.GetItemIcon("demo.png"); err != nil || icon.Base64 != "demo.png" {
		t.Fatalf("icon forwarding failed: %#v %v", icon, err)
	}

	items, err := service.ListOptionalInstalls()
	if err != nil || len(items) != 1 || client.listCalls != 1 {
		t.Fatalf("list forwarding failed: items=%#v calls=%d err=%v", items, client.listCalls, err)
	}
	if accepted, err := service.InstallItem(" demo ", ""); err != nil || accepted.OperationID != "op-1" || client.installName != "demo" {
		t.Fatalf("install forwarding failed: accepted=%#v name=%q err=%v", accepted, client.installName, err)
	}
	if accepted, err := service.RemoveItem(" demo ", ""); err != nil || accepted.OperationID != "op-1" || client.removeName != "demo" {
		t.Fatalf("remove forwarding failed: accepted=%#v name=%q err=%v", accepted, client.removeName, err)
	}
	if _, err := service.InstallItem("demo", " claude-skills "); err != nil || client.placement != "claude-skills" {
		t.Fatalf("install placement forwarding failed: placement=%q err=%v", client.placement, err)
	}
	if _, err := service.RemoveItem("demo", "codex-skills"); err != nil || client.placement != "codex-skills" {
		t.Fatalf("remove placement forwarding failed: placement=%q err=%v", client.placement, err)
	}

	client.installName = ""
	client.removeName = ""
	if _, err := service.InstallItem(" \t", ""); err == nil || client.installName != "" {
		t.Fatal("blank install item was forwarded")
	}
	if _, err := service.RemoveItem("", ""); err == nil || client.removeName != "" {
		t.Fatal("blank remove item was forwarded")
	}
	if err := service.WatchOperation(" "); err == nil || client.streamID != "" {
		t.Fatal("blank operation ID was forwarded")
	}
	if err := service.CancelOperation(" op-1 "); err != nil || client.cancelID != "op-1" {
		t.Fatalf("cancel forwarding failed: id=%q err=%v", client.cancelID, err)
	}
	client.cancelID = ""
	if err := service.CancelOperation(""); err == nil || client.cancelID != "" {
		t.Fatal("blank cancel operation ID was forwarded")
	}
}

// A bound call before ServiceStartup must error rather than pass a nil context
// to the pipe client, which panics on Windows.
func TestUIServiceWithoutStartupRejectsCalls(t *testing.T) {
	client := &fakeServiceClient{stream: func(context.Context, func(sofcatservice.OperationStatus) error) error {
		t.Fatal("stream called without a running service")
		return nil
	}}
	service := &UIService{client: client, logger: discardLogger()}

	if _, err := service.ListOptionalInstalls(); err == nil || client.listCalls != 0 {
		t.Fatalf("list forwarded without startup: calls=%d err=%v", client.listCalls, err)
	}
	if _, err := service.InstallItem("demo", ""); err == nil || client.installName != "" {
		t.Fatalf("install forwarded without startup: name=%q err=%v", client.installName, err)
	}
	if _, err := service.RemoveItem("demo", ""); err == nil || client.removeName != "" {
		t.Fatalf("remove forwarded without startup: name=%q err=%v", client.removeName, err)
	}
	if err := service.WatchOperation("op-1"); err == nil || client.streamID != "" {
		t.Fatalf("watch forwarded without startup: id=%q err=%v", client.streamID, err)
	}
	if _, err := service.GetBranding(); err == nil {
		t.Fatal("branding forwarded without startup")
	}
	if _, err := service.GetItemIcon("demo.png"); err == nil {
		t.Fatal("icon forwarded without startup")
	}
	if err := service.CancelOperation("op-1"); err == nil || client.cancelID != "" {
		t.Fatalf("cancel forwarded without startup: id=%q err=%v", client.cancelID, err)
	}
}

func TestUIServiceWatchEmitsOperationStatus(t *testing.T) {
	app := testApplication()
	status := sofcatservice.OperationStatus{OperationID: "op-2", ItemName: "demo", DisplayName: "Demo", State: "Succeeded"}
	client := &fakeServiceClient{stream: func(_ context.Context, callback func(sofcatservice.OperationStatus) error) error {
		return callback(status)
	}}
	service := &UIService{client: client, logger: discardLogger()}
	if err := service.ServiceStartup(context.Background(), application.ServiceOptions{}); err != nil {
		t.Fatal(err)
	}

	events := make(chan sofcatservice.OperationStatus, 1)
	removeListener := app.Event.On(operationStatusEvent, func(event *application.CustomEvent) {
		events <- event.Data.(sofcatservice.OperationStatus)
	})
	defer removeListener()

	if err := service.WatchOperation(" op-2 "); err != nil {
		t.Fatalf("watch failed: %v", err)
	}
	select {
	case got := <-events:
		if got.OperationID != "op-2" || got.State != "Succeeded" || client.streamID != "op-2" {
			t.Fatalf("unexpected emitted status: %#v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for operation status event")
	}
}

// Every streamed record must reach the frontend carrying its own operation ID
// and item identity, including the non-terminal dependency records.
func TestUIServiceWatchEmitsEveryRecordWithOperationID(t *testing.T) {
	app := testApplication()
	records := []sofcatservice.OperationStatus{
		{OperationID: "op-many", ItemName: "DemoOptional", DisplayName: "Demo Optional", State: "Queued"},
		{OperationID: "op-many", ItemName: "DemoUpdater", DisplayName: "Demo Updater", State: "Installing", ProgressPercent: new(10)},
		{OperationID: "op-many", ItemName: "DemoUpdater", DisplayName: "Demo Updater", State: "ItemFailed"},
		{OperationID: "op-many", ItemName: "DemoOptional", DisplayName: "Demo Optional", State: "Installing", ProgressPercent: new(5)},
		{OperationID: "op-many", ItemName: "DemoOptional", DisplayName: "Demo Optional", State: "Succeeded"},
	}
	client := &fakeServiceClient{stream: func(_ context.Context, callback func(sofcatservice.OperationStatus) error) error {
		for _, record := range records {
			if err := callback(record); err != nil {
				return err
			}
		}
		return nil
	}}
	service := &UIService{client: client, logger: discardLogger(), ctx: context.Background(), app: app}

	events := make(chan sofcatservice.OperationStatus, len(records))
	removeListener := app.Event.On(operationStatusEvent, func(event *application.CustomEvent) {
		events <- event.Data.(sofcatservice.OperationStatus)
	})
	defer removeListener()

	if err := service.WatchOperation("op-many"); err != nil {
		t.Fatalf("watch failed: %v", err)
	}
	// Wails dispatches each listener callback in its own goroutine, so delivery
	// order is not guaranteed; assert that every record arrives instead.
	var emitted []sofcatservice.OperationStatus
	for range records {
		select {
		case got := <-events:
			emitted = append(emitted, got)
		case <-time.After(time.Second):
			t.Fatalf("timed out after %d of %d records", len(emitted), len(records))
		}
	}
	for _, want := range records {
		if !slices.ContainsFunc(emitted, func(got sofcatservice.OperationStatus) bool { return reflect.DeepEqual(got, want) }) {
			t.Fatalf("record was never emitted: %#v", want)
		}
	}
}

// A stream failure must surface as an error; the UI decides what to display and
// must never receive a fabricated terminal record.
func TestUIServiceWatchErrorEmitsNoTerminalEvent(t *testing.T) {
	app := testApplication()
	progress := sofcatservice.OperationStatus{OperationID: "op-broken", ItemName: "DemoOptional", DisplayName: "Demo Optional", State: "Downloading", ProgressPercent: new(40)}
	want := errors.New("operation stream ended before a terminal event")
	client := &fakeServiceClient{stream: func(_ context.Context, callback func(sofcatservice.OperationStatus) error) error {
		if err := callback(progress); err != nil {
			return err
		}
		return want
	}}
	service := &UIService{client: client, logger: discardLogger(), ctx: context.Background(), app: app}

	events := make(chan sofcatservice.OperationStatus, 4)
	removeListener := app.Event.On(operationStatusEvent, func(event *application.CustomEvent) {
		events <- event.Data.(sofcatservice.OperationStatus)
	})
	defer removeListener()

	if err := service.WatchOperation("op-broken"); !errors.Is(err, want) {
		t.Fatalf("expected the stream error, got %v", err)
	}
	select {
	case got := <-events:
		if !reflect.DeepEqual(got, progress) {
			t.Fatalf("emitted %#v, want the single progress record %#v", got, progress)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for the progress record")
	}
	select {
	case got := <-events:
		t.Fatalf("a failed stream emitted an extra event: %#v", got)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestUIServiceWatchCancellationAndError(t *testing.T) {
	app := testApplication()

	t.Run("cancellation", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		started := make(chan struct{})
		client := &fakeServiceClient{stream: func(ctx context.Context, _ func(sofcatservice.OperationStatus) error) error {
			close(started)
			<-ctx.Done()
			return ctx.Err()
		}}
		service := &UIService{client: client, logger: discardLogger()}
		if err := service.ServiceStartup(ctx, application.ServiceOptions{}); err != nil {
			t.Fatal(err)
		}
		result := make(chan error, 1)
		go func() { result <- service.WatchOperation("op-cancel") }()
		<-started
		cancel()
		if err := <-result; !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	})

	t.Run("client error", func(t *testing.T) {
		want := errors.New("stream failed")
		client := &fakeServiceClient{stream: func(context.Context, func(sofcatservice.OperationStatus) error) error { return want }}
		service := &UIService{client: client, logger: discardLogger(), ctx: context.Background(), app: app}
		if err := service.WatchOperation("op-error"); !errors.Is(err, want) {
			t.Fatalf("expected stream error, got %v", err)
		}
	})
}

var (
	appOnce sync.Once
	testApp *application.App
)

func testApplication() *application.App {
	appOnce.Do(func() {
		testApp = application.New(application.Options{
			Logger: discardLogger(),
			Assets: application.AssetOptions{Handler: http.NotFoundHandler()},
		})
	})
	return testApp
}

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// The window chrome comes from the branding fetched before the window opens,
// and falls back to the defaults when the service is down or nothing is set.
func TestStartupBrandingAndWindowTitle(t *testing.T) {
	get := func(b branding.Branding, err error) func(context.Context) (branding.Branding, error) {
		return func(context.Context) (branding.Branding, error) { return b, err }
	}
	for _, tt := range []struct {
		get  func(context.Context) (branding.Branding, error)
		want string
	}{
		{get(branding.Branding{Title: "Acme Software Center"}, nil), "Acme Software Center"},
		{get(branding.Branding{}, nil), defaultWindowTitle},
		{get(branding.Branding{Title: "ignored"}, errors.New("pipe down")), defaultWindowTitle},
	} {
		if got := windowTitle(startupBranding(tt.get, discardLogger())); got != tt.want {
			t.Errorf("windowTitle = %q, want %q", got, tt.want)
		}
	}
}

// The window icon is the PNG logo when there is one, else the embedded sofcat.
func TestWindowIcon(t *testing.T) {
	if len(defaultIcon) == 0 || string(defaultIcon[1:4]) != "PNG" {
		t.Fatalf("embedded default icon is not a PNG")
	}
	logo := []byte("\x89PNG\r\n\x1a\nfake")
	encoded := base64.StdEncoding.EncodeToString(logo)
	if got := windowIcon(branding.Branding{LogoMime: "image/png", LogoBase64: encoded}); string(got) != string(logo) {
		t.Errorf("PNG logo was not used as the window icon")
	}
	for _, b := range []branding.Branding{
		{},
		{LogoMime: "image/svg+xml", LogoBase64: encoded},
		{LogoMime: "image/png", LogoBase64: "not base64!"},
		{LogoMime: "image/png", LogoBase64: encoded, BannerStyle: "logo"},
	} {
		if got := windowIcon(b); string(got) != string(defaultIcon) {
			t.Errorf("windowIcon(%+v) did not fall back to the default", b)
		}
	}
}

// The caption takes the accent as a COLORREF with contrasting text, in every
// mode, and an unset or invalid accent leaves the system theme alone.
func TestCaptionTheme(t *testing.T) {
	green := captionTheme("#0b6e4f")
	if green.LightModeActive == nil || green.DarkModeInactive == nil {
		t.Fatalf("accent did not set every mode")
	}
	if got := *green.LightModeActive.TitleBarColour; got != 0x4f6e0b {
		t.Errorf("caption COLORREF = %#x, want 0x4f6e0b (BGR)", got)
	}
	if got := *green.LightModeActive.TitleTextColour; got != 0xffffff {
		t.Errorf("dark accent should get white text, got %#x", got)
	}
	if got := *captionTheme("#f6f6f7").LightModeActive.TitleTextColour; got != 0x000000 {
		t.Errorf("light accent should get black text, got %#x", got)
	}
	for _, accent := range []string{"", "#0b6e4", "0b6e4f", "#gggggg"} {
		if got := captionTheme(accent); got != (application.ThemeSettings{}) {
			t.Errorf("captionTheme(%q) should be the zero theme", accent)
		}
	}
}

// stubCloseApps replaces the close seams: close records what it was asked to
// close, and running reports stillRunning(polls) on the polls-th check.
func stubCloseApps(t *testing.T, timeout time.Duration, stillRunning func(polls int) []string) *[]string {
	t.Helper()
	origClose, origRunning, origInterval, origTimeout := closeApps, runningApps, closePollInterval, closeTimeout
	t.Cleanup(func() {
		closeApps, runningApps, closePollInterval, closeTimeout = origClose, origRunning, origInterval, origTimeout
	})
	var asked []string
	polls := 0
	closeApps = func(apps []string) error { asked = apps; return nil }
	runningApps = func([]string) ([]string, error) { polls++; return stillRunning(polls), nil }
	closePollInterval = time.Millisecond
	closeTimeout = timeout
	return &asked
}

// The storefront retries the deferred item only when every app is gone, so an
// app that quits after a moment must be waited for, and the result must be an
// empty list, not null, for the frontend's length check.
func TestCloseBlockingAppsWaitsForApps(t *testing.T) {
	asked := stubCloseApps(t, time.Second, func(polls int) []string {
		if polls < 3 {
			return []string{"notepad"}
		}
		return nil
	})
	service := &UIService{logger: discardLogger(), ctx: context.Background()}

	remaining, err := service.CloseBlockingApps([]string{" notepad ", ""})
	if err != nil || remaining == nil || len(remaining) != 0 {
		t.Fatalf("remaining = %#v, err = %v; want an empty list", remaining, err)
	}
	if !slices.Equal(*asked, []string{"notepad"}) {
		t.Errorf("asked to close %v, want the trimmed names", *asked)
	}
}

// An app that declines to close (an unsaved document, an elevated window) is
// reported after the timeout, so the user is told to close it themselves.
func TestCloseBlockingAppsReportsStillRunning(t *testing.T) {
	stubCloseApps(t, 10*time.Millisecond, func(int) []string { return []string{"notepad"} })
	service := &UIService{logger: discardLogger(), ctx: context.Background()}

	if remaining, err := service.CloseBlockingApps([]string{"notepad", "excel"}); err != nil || !slices.Equal(remaining, []string{"notepad"}) {
		t.Fatalf("remaining = %#v, err = %v; want notepad", remaining, err)
	}
}

// Closing the storefront ends the wait instead of holding it for the timeout.
func TestCloseBlockingAppsStopsOnShutdown(t *testing.T) {
	stubCloseApps(t, time.Hour, func(int) []string { return []string{"notepad"} })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := &UIService{logger: discardLogger(), ctx: ctx}

	if _, err := service.CloseBlockingApps([]string{"notepad"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

// Nothing is closed for an empty or oversized list, or before startup.
func TestCloseBlockingAppsRejectsInput(t *testing.T) {
	asked := stubCloseApps(t, time.Second, func(int) []string { return nil })
	started := &UIService{logger: discardLogger(), ctx: context.Background()}

	if _, err := started.CloseBlockingApps([]string{" ", ""}); err == nil {
		t.Error("blank names accepted")
	}
	tooMany := slices.Repeat([]string{"notepad"}, maxCloseApps+1)
	if _, err := started.CloseBlockingApps(tooMany); err == nil {
		t.Error("oversized list accepted")
	}
	if _, err := (&UIService{logger: discardLogger()}).CloseBlockingApps([]string{"notepad"}); err == nil {
		t.Error("close accepted before startup")
	}
	if *asked != nil {
		t.Errorf("asked to close %v", *asked)
	}
}
