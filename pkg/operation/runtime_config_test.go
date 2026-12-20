package operation

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zph/mup/pkg/deploy"
	"github.com/zph/mup/pkg/executor"
	"github.com/zph/mup/pkg/plan"
	"github.com/zph/mup/pkg/simulation"
	"github.com/zph/mup/pkg/topology"
	"gopkg.in/yaml.v3"
)

const (
	runtimeConfigTestCluster = "runtime-config"
	runtimeConfigTestVersion = "7.0"
	runtimeConfigTopology    = `
global:
  runtime_config:
    setParameter:
      enableTestCommands: 1
      logLevel: 1
mongod_servers:
  - host: localhost
    port: 30001
    replica_set: shard1
    runtime_config:
      setParameter:
        logLevel: 3
mongos_servers:
  - host: localhost
    port: 30002
config_servers:
  - host: localhost
    port: 30003
    replica_set: cfg
`
)

// renderPlannedConfigs plans a deployment of the topology and runs every
// generate-config operation, returning the decoded config file per role.
func renderPlannedConfigs(t *testing.T, topologyYAML string) map[string]map[string]any {
	t.Helper()
	dir := t.TempDir()
	topologyPath := filepath.Join(dir, "topology.yaml")
	require.NoError(t, os.WriteFile(topologyPath, []byte(topologyYAML), 0o600))
	topo, err := topology.ParseTopologyFile(topologyPath)
	require.NoError(t, err)

	planner, err := deploy.NewDeployPlanner(&deploy.PlannerConfig{
		ClusterName: runtimeConfigTestCluster,
		Version:     runtimeConfigTestVersion,
		Topology:    topo,
		// Planning checks port availability; the simulated executor keeps the
		// test independent of what is listening on this machine.
		Executors: map[string]executor.Executor{"localhost": simulation.NewExecutor(simulation.NewConfig())},
		MetaDir:   filepath.Join(dir, "meta"),
		IsLocal:   true,
	})
	require.NoError(t, err)
	deployPlan, err := planner.GeneratePlan(context.Background())
	require.NoError(t, err)

	handler, err := NewGenerateConfigHandler()
	require.NoError(t, err)

	configs := make(map[string]map[string]any)
	for _, phase := range deployPlan.Phases {
		for i := range phase.Operations {
			op := &phase.Operations[i]
			if op.Type != plan.OpGenerateConfig {
				continue
			}
			_, err := handler.Execute(context.Background(), op, executor.NewLocalExecutor())
			require.NoError(t, err)

			configPath, ok := op.Params["config_path"].(string)
			require.True(t, ok)
			content, err := os.ReadFile(configPath)
			require.NoError(t, err)
			var decoded map[string]any
			require.NoError(t, yaml.Unmarshal(content, &decoded))
			role, ok := op.Params["role"].(string)
			require.True(t, ok)
			configs[role] = decoded
		}
	}
	return configs
}

// LOCAL-046, LOCAL-047: a topology's runtime_config reaches the config file of
// every node type, with the node's values overriding the global ones.
func TestGenerateConfig_RendersTopologyRuntimeConfig(t *testing.T) {
	configs := renderPlannedConfigs(t, runtimeConfigTopology)

	require.Len(t, configs, 3)
	for _, role := range []string{"configsvr", "mongos"} {
		assert.Equal(t, map[string]any{"enableTestCommands": 1, "logLevel": 1},
			configs[role]["setParameter"], role)
	}
	shard := configs["shardsvr"]
	assert.Equal(t, map[string]any{"enableTestCommands": 1, "logLevel": 3}, shard["setParameter"])

	net, ok := shard["net"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 30001, net["port"], "settings mup renders are kept")
	replication, ok := shard["replication"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "shard1", replication["replSetName"])
	// LOCAL-060: lean local oplog and cache defaults
	assert.Equal(t, 64, replication["oplogSizeMB"])
	storage := shard["storage"].(map[string]any)
	wt := storage["wiredTiger"].(map[string]any)
	engineCfg := wt["engineConfig"].(map[string]any)
	assert.Equal(t, 0.25, engineCfg["cacheSizeGB"])
}

// LOCAL-046: runtime_config that went through a JSON plan file still renders.
func TestGenerateConfig_RuntimeConfigSurvivesPlanSerialization(t *testing.T) {
	handler, err := NewGenerateConfigHandler()
	require.NoError(t, err)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "mongod.conf")
	op := &plan.PlannedOperation{
		Type: plan.OpGenerateConfig,
		Params: map[string]interface{}{
			"config_path": configPath,
			"role":        "standalone",
			"version":     runtimeConfigTestVersion,
			"port":        float64(30001),
			"data_dir":    filepath.Join(dir, "data"),
			"log_dir":     filepath.Join(dir, "log"),
			"runtime_config": map[string]interface{}{
				"setParameter": map[string]interface{}{"enableTestCommands": float64(1)},
			},
		},
	}

	_, err = handler.Execute(context.Background(), op, executor.NewLocalExecutor())
	require.NoError(t, err)

	content, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Contains(t, string(content), "setParameter:\n  enableTestCommands: 1\n")
}

// LOCAL-046: a runtime_config parameter of the wrong shape fails the operation.
func TestGenerateConfig_RejectsMalformedRuntimeConfigParam(t *testing.T) {
	handler, err := NewGenerateConfigHandler()
	require.NoError(t, err)
	dir := t.TempDir()
	op := &plan.PlannedOperation{
		Type: plan.OpGenerateConfig,
		Params: map[string]interface{}{
			"config_path":    filepath.Join(dir, "mongod.conf"),
			"role":           "standalone",
			"version":        runtimeConfigTestVersion,
			"port":           30001,
			"data_dir":       filepath.Join(dir, "data"),
			"log_dir":        filepath.Join(dir, "log"),
			"runtime_config": "setParameter",
		},
	}

	_, err = handler.Execute(context.Background(), op, executor.NewLocalExecutor())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "runtime_config")
}

// LOCAL-048: a plan whose runtime_config overrides a managed key is refused at
// render time, whatever validated the topology it came from.
func TestGenerateConfig_RejectsManagedKeyInRuntimeConfigParam(t *testing.T) {
	handler, err := NewGenerateConfigHandler()
	require.NoError(t, err)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "mongod.conf")
	op := &plan.PlannedOperation{
		Type: plan.OpGenerateConfig,
		Params: map[string]interface{}{
			"config_path":    configPath,
			"role":           "standalone",
			"version":        runtimeConfigTestVersion,
			"port":           30001,
			"data_dir":       filepath.Join(dir, "data"),
			"log_dir":        filepath.Join(dir, "log"),
			"runtime_config": map[string]interface{}{"net": map[string]interface{}{"port": 1}},
		},
	}

	_, err = handler.Execute(context.Background(), op, executor.NewLocalExecutor())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "net.port")
	assert.NoFileExists(t, configPath)
}

// LOCAL-049: a mongos config refuses sections only mongod accepts.
func TestGenerateConfig_MongosRejectsMongodOnlySection(t *testing.T) {
	handler, err := NewGenerateConfigHandler()
	require.NoError(t, err)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "mongos.conf")
	op := &plan.PlannedOperation{
		Type: plan.OpGenerateConfig,
		Params: map[string]interface{}{
			"config_path":    configPath,
			"role":           "mongos",
			"version":        runtimeConfigTestVersion,
			"port":           30002,
			"log_dir":        filepath.Join(dir, "log"),
			"config_db":      "cfg/localhost:30003",
			"runtime_config": map[string]interface{}{"storage": map[string]interface{}{"directoryPerDB": true}},
		},
	}

	_, err = handler.Execute(context.Background(), op, executor.NewLocalExecutor())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "storage")
	assert.NoFileExists(t, configPath)
}
