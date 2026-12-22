package authsome_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/device"
	"github.com/xraph/authsome/id"
	"github.com/xraph/authsome/session"
	"github.com/xraph/authsome/store"
	"github.com/xraph/authsome/store/memory"
)

// plainStore is a custom store written before the per-app lists existed:
// embedding the interface hides the memory store's optional methods.
type plainStore struct {
	store.Store
	listErr error
}

func (s plainStore) ListSessions(ctx context.Context, limit int) ([]*session.Session, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Store.ListSessions(ctx, limit)
}

func (s plainStore) ListDevices(ctx context.Context, limit int) ([]*device.Device, error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	return s.Store.ListDevices(ctx, limit)
}

func TestListAppRows_WithAndWithoutTheOptionalLookup(t *testing.T) {
	ctx := context.Background()
	for name, wrap := range map[string]func(*memory.Store) store.Store{
		"built-in store": func(s *memory.Store) store.Store { return s },
		"custom store":   func(s *memory.Store) store.Store { return plainStore{Store: s} },
	} {
		t.Run(name, func(t *testing.T) {
			mem := memory.New()
			eng, _ := newTestEngineWith(t, mem, authsome.WithStore(wrap(mem)))
			mine, other := id.NewAppID(), id.NewAppID()
			at := time.Now()
			var sessions, devices []string
			for i, appID := range []id.AppID{other, mine, other, mine, mine} {
				when := at.Add(-time.Duration(i) * time.Minute)
				uid := id.NewUserID()
				sess := &session.Session{ID: id.NewSessionID(), AppID: appID, UserID: uid, Token: uid.String(), CreatedAt: when, ExpiresAt: at.Add(time.Hour)}
				require.NoError(t, mem.CreateSession(ctx, sess))
				dev := &device.Device{ID: id.NewDeviceID(), AppID: appID, UserID: uid, LastSeenAt: when}
				require.NoError(t, mem.CreateDevice(ctx, dev))
				if appID == mine {
					sessions = append(sessions, sess.ID.String())
					devices = append(devices, dev.ID.String())
				}
			}

			gotSessions, err := eng.ListAppSessions(ctx, mine, 2)
			require.NoError(t, err)
			require.Len(t, gotSessions, 2)
			assert.Equal(t, sessions[:2], []string{gotSessions[0].ID.String(), gotSessions[1].ID.String()})
			gotSessions, err = eng.ListAppSessions(ctx, mine, 0)
			require.NoError(t, err)
			assert.Len(t, gotSessions, 3)

			gotDevices, err := eng.ListAppDevices(ctx, mine, 2)
			require.NoError(t, err)
			require.Len(t, gotDevices, 2)
			assert.Equal(t, devices[:2], []string{gotDevices[0].ID.String(), gotDevices[1].ID.String()})
		})
	}
}

func TestListAppRows_CustomStoreFailureIsReported(t *testing.T) {
	mem := memory.New()
	boom := errors.New("boom")
	eng, _ := newTestEngineWith(t, mem, authsome.WithStore(plainStore{Store: mem, listErr: boom}))

	_, err := eng.ListAppSessions(context.Background(), id.NewAppID(), 1)
	assert.ErrorIs(t, err, boom)
	_, err = eng.ListAppDevices(context.Background(), id.NewAppID(), 1)
	assert.ErrorIs(t, err, boom)
}
