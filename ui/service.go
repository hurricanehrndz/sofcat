package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hurricanehrndz/sofcat/pkg/branding"
	sofcatservice "github.com/hurricanehrndz/sofcat/pkg/service"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const operationStatusEvent = "sofcat:operation-status"

type serviceClient interface {
	ListOptionalInstalls(context.Context) ([]sofcatservice.OptionalInstallItem, error)
	GetBranding(context.Context) (branding.Branding, error)
	GetItemIcon(context.Context, string) (sofcatservice.ItemIcon, error)
	InstallItem(context.Context, string, string) (sofcatservice.AcceptedOperation, error)
	RemoveItem(context.Context, string, string) (sofcatservice.AcceptedOperation, error)
	StreamOperationStatus(context.Context, string, func(sofcatservice.OperationStatus) error) error
	CancelOperation(context.Context, string) error
}

// UIService is the complete Wails-bound backend surface.
type UIService struct {
	client serviceClient
	logger *slog.Logger
	ctx    context.Context
	app    *application.App
}

//nolint:unparam // Wails ServiceStartup contract requires the error result
func (s *UIService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	s.ctx = ctx
	s.app = application.Get()
	s.logger.Debug("service started", "result", "ok")
	return nil
}

// callContext returns the Wails application context, refusing calls that arrive
// before startup so a nil context never reaches the pipe client.
func (s *UIService) callContext() (context.Context, error) {
	if s.ctx == nil {
		return nil, errors.New("UI service is not running")
	}
	return s.ctx, nil
}

func (s *UIService) ListOptionalInstalls() ([]sofcatservice.OptionalInstallItem, error) {
	started := time.Now()
	ctx, err := s.callContext()
	if err != nil {
		s.logResult("ListOptionalInstalls", "", err, started)
		return nil, err
	}
	items, err := s.client.ListOptionalInstalls(ctx)
	s.logResult("ListOptionalInstalls", "", err, started)
	return items, err
}

// GetBranding returns the organisation branding the service resolved from policy
// and config. The UI never reads either source itself.
func (s *UIService) GetBranding() (branding.Branding, error) {
	started := time.Now()
	ctx, err := s.callContext()
	if err != nil {
		s.logResult("GetBranding", "", err, started)
		return branding.Branding{}, err
	}
	b, err := s.client.GetBranding(ctx)
	s.logResult("GetBranding", "", err, started)
	return b, err
}

// GetItemIcon returns the icon the service cached under iconName, an item's
// iconName; both fields are empty when it holds none. The UI never fetches an
// icon itself.
func (s *UIService) GetItemIcon(iconName string) (sofcatservice.ItemIcon, error) {
	started := time.Now()
	ctx, err := s.callContext()
	if err != nil {
		s.logResult("GetItemIcon", "", err, started)
		return sofcatservice.ItemIcon{}, err
	}
	icon, err := s.client.GetItemIcon(ctx, iconName)
	s.logResult("GetItemIcon", "", err, started)
	return icon, err
}

// InstallItem selects itemName, only in placement when one is named; "" is
// every placement.
func (s *UIService) InstallItem(itemName, placement string) (sofcatservice.AcceptedOperation, error) {
	return s.mutate("InstallItem", itemName, placement, s.client.InstallItem)
}

// RemoveItem deselects itemName, or only placement when one is named.
func (s *UIService) RemoveItem(itemName, placement string) (sofcatservice.AcceptedOperation, error) {
	return s.mutate("RemoveItem", itemName, placement, s.client.RemoveItem)
}

func (s *UIService) mutate(operation, itemName, placement string, call func(context.Context, string, string) (sofcatservice.AcceptedOperation, error)) (sofcatservice.AcceptedOperation, error) {
	started := time.Now()
	itemName = strings.TrimSpace(itemName)
	if itemName == "" {
		err := errors.New("itemName is required")
		s.logResult(operation, "", err, started)
		return sofcatservice.AcceptedOperation{}, err
	}
	ctx, err := s.callContext()
	if err != nil {
		s.logResult(operation, "", err, started)
		return sofcatservice.AcceptedOperation{}, err
	}
	accepted, err := call(ctx, itemName, strings.TrimSpace(placement))
	s.logResult(operation, accepted.OperationID, err, started)
	return accepted, err
}

func (s *UIService) WatchOperation(operationID string) error {
	started := time.Now()
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		err := errors.New("operationId is required")
		s.logResult("WatchOperation", "", err, started)
		return err
	}
	ctx, err := s.callContext()
	if err == nil && s.app == nil {
		err = errors.New("UI service is not running")
	}
	if err != nil {
		s.logResult("WatchOperation", operationID, err, started)
		return err
	}

	err = s.client.StreamOperationStatus(ctx, operationID, func(status sofcatservice.OperationStatus) error {
		s.logger.Debug(
			"operation status",
			"operation", "WatchOperation",
			"operationId", status.OperationID,
			"state", status.State,
		)
		s.app.Event.Emit(operationStatusEvent, status)
		return nil
	})
	s.logResult("WatchOperation", operationID, err, started)
	return err
}

// CancelOperation asks the service to cancel an operation whose item has not
// been acted on yet. A refusal comes back as an error carrying the service's
// operation_not_cancelable message.
func (s *UIService) CancelOperation(operationID string) error {
	started := time.Now()
	operationID = strings.TrimSpace(operationID)
	if operationID == "" {
		err := errors.New("operationId is required")
		s.logResult("CancelOperation", "", err, started)
		return err
	}
	ctx, err := s.callContext()
	if err == nil {
		err = s.client.CancelOperation(ctx, operationID)
	}
	s.logResult("CancelOperation", operationID, err, started)
	return err
}

// CloseBlockingApps asks the user's own running instances of apps, an item's
// blocking apps from a Deferred record, to close as their close button would,
// waits up to 10 seconds, and returns those still running. It never force
// quits; the user retries the item once the list is empty.
func (s *UIService) CloseBlockingApps(apps []string) ([]string, error) {
	started := time.Now()
	var names []string
	for _, app := range apps {
		if app = strings.TrimSpace(app); app != "" {
			names = append(names, app)
		}
	}
	if len(names) == 0 || len(names) > maxCloseApps {
		err := fmt.Errorf("between 1 and %d apps are required", maxCloseApps)
		s.logResult("CloseBlockingApps", "", err, started)
		return nil, err
	}
	ctx, err := s.callContext()
	if err != nil {
		s.logResult("CloseBlockingApps", "", err, started)
		return nil, err
	}
	remaining, err := closeAndWait(ctx, names)
	s.logResult("CloseBlockingApps", "", err, started)
	return remaining, err
}

func (s *UIService) logResult(operation, operationID string, err error, started time.Time) {
	result := "ok"
	if errors.Is(err, context.Canceled) {
		result = "canceled"
	} else if err != nil {
		result = "error"
	}
	args := []any{
		"operation", operation,
		"result", result,
		"durationMs", time.Since(started).Milliseconds(),
	}
	if operationID != "" {
		args = append(args, "operationId", operationID)
	}
	if err != nil {
		args = append(args, "error", err)
	}
	s.logger.Debug("binding call completed", args...)
}
