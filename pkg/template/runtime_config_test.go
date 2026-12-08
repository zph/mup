package template

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const renderedMongodFixture = `# rendered by mup
net:
  port: 30000
  bindIp: 127.0.0.1
storage:
  dbPath: /data/db
  directoryPerDB: 0123
  wiredTiger:
    engineConfig:
      cacheSizeGB: 1
`

func decodeConfig(t *testing.T, content []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	require.NoError(t, yaml.Unmarshal(content, &decoded))
	return decoded
}

// LOCAL-046: runtime_config is merged into the rendered config at every nesting level.
func TestApplyRuntimeConfig_MergesIntoRenderedConfig(t *testing.T) {
	overrides := map[string]any{
		"setParameter": map[string]any{"enableTestCommands": 1},
		"storage": map[string]any{
			"wiredTiger": map[string]any{"engineConfig": map[string]any{"cacheSizeGB": 2}},
		},
	}

	merged, err := ApplyRuntimeConfig([]byte(renderedMongodFixture), overrides)
	require.NoError(t, err)

	config := decodeConfig(t, merged)
	assert.Equal(t, map[string]any{"enableTestCommands": 1}, config["setParameter"])
	assert.Equal(t, map[string]any{"port": 30000, "bindIp": "127.0.0.1"}, config["net"])
	storage, ok := config["storage"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "/data/db", storage["dbPath"])

	assert.Contains(t, string(merged), "# rendered by mup\n", "template comments are kept")
	assert.Contains(t, string(merged), "directoryPerDB: 0123\n", "untouched settings keep the text the template gave them")
	assert.Equal(t, map[string]any{"engineConfig": map[string]any{"cacheSizeGB": 2}}, storage["wiredTiger"])
}

// LOCAL-046: a node without runtime_config gets the rendered config untouched.
func TestApplyRuntimeConfig_EmptyOverridesLeaveConfigUnchanged(t *testing.T) {
	merged, err := ApplyRuntimeConfig([]byte(renderedMongodFixture), nil)
	require.NoError(t, err)
	assert.Equal(t, renderedMongodFixture, string(merged))
}

// LOCAL-046: values that went through a JSON plan file (float64) still render as integers.
func TestApplyRuntimeConfig_RendersWholeFloatsAsIntegers(t *testing.T) {
	merged, err := ApplyRuntimeConfig([]byte(renderedMongodFixture),
		map[string]any{"setParameter": map[string]any{"enableTestCommands": float64(1)}})
	require.NoError(t, err)
	assert.Contains(t, string(merged), "enableTestCommands: 1\n")
}

// LOCAL-046: a large whole number from a JSON plan file is not written in
// exponent notation.
func TestApplyRuntimeConfig_RendersLargeWholeFloatsAsIntegers(t *testing.T) {
	const largeValue = float64(1 << 60)
	merged, err := ApplyRuntimeConfig([]byte(renderedMongodFixture),
		map[string]any{"setParameter": map[string]any{"big": largeValue}})
	require.NoError(t, err)
	assert.Contains(t, string(merged), "big: 1152921504606846976\n")
}
