package device

import (
	"context"

	"github.com/xraph/authsome/id"
)

// Store defines the persistence interface for device tracking operations.
type Store interface {
	CreateDevice(ctx context.Context, d *Device) error
	GetDevice(ctx context.Context, deviceID id.DeviceID) (*Device, error)
	GetDeviceByFingerprint(ctx context.Context, userID id.UserID, fingerprint string) (*Device, error)
	UpdateDevice(ctx context.Context, d *Device) error
	DeleteDevice(ctx context.Context, deviceID id.DeviceID) error
	ListUserDevices(ctx context.Context, userID id.UserID) ([]*Device, error)
	// ListDevices returns the most recent devices across all users, up to limit.
	ListDevices(ctx context.Context, limit int) ([]*Device, error)
}

// AppLister is implemented by stores that can list one app's devices. It is
// optional, so a store written against Store keeps compiling: without it the
// engine lists devices across apps and drops the foreign ones, which can miss
// an app's older devices on a busy deployment.
type AppLister interface {
	// ListAppDevices returns the app's most recently seen devices, up to limit.
	ListAppDevices(ctx context.Context, appID id.AppID, limit int) ([]*Device, error)
}
