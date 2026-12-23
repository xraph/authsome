package plugin_test

import (
	"testing"

	authsome "github.com/xraph/authsome"
	"github.com/xraph/authsome/plugin"
)

// These capability interfaces exist so plugins can reach engine methods
// without importing the concrete type. If the engine ever loses one of
// the methods, this fails at compile time rather than at runtime in a receiver.
func TestEngineSatisfiesCapabilities(_ *testing.T) {
	var _ plugin.SessionRevoker = (*authsome.Engine)(nil)
	var _ plugin.DispatcherProvider = (*authsome.Engine)(nil)
	var _ plugin.ActAsChecker = (*authsome.Engine)(nil)
}
