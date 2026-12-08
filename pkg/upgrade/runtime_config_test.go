package upgrade

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zph/mup/pkg/topology"
)

const runtimeConfigTestPort = 30000

// LOCAL-050: an upgrade refuses stored runtime_config it could not render,
// before it changes anything.
func TestValidateStoredRuntimeConfig(t *testing.T) {
	valid := &topology.Topology{Mongod: []topology.MongodNode{{
		Host: "localhost", Port: runtimeConfigTestPort,
		RuntimeConfig: map[string]any{"setParameter": map[string]any{"enableTestCommands": 1}},
	}}}
	assert.NoError(t, validateStoredRuntimeConfig(valid))
	assert.NoError(t, validateStoredRuntimeConfig(nil))

	managed := &topology.Topology{Mongod: []topology.MongodNode{{
		Host: "localhost", Port: runtimeConfigTestPort,
		RuntimeConfig: map[string]any{"net": map[string]any{"port": 1}},
	}}}
	err := validateStoredRuntimeConfig(managed)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "net.port")
	assert.Contains(t, err.Error(), "meta.yaml")
}
