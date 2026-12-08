package topology

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	runtimeConfigTestPort = 30000
	setParameterSection   = "setParameter"
)

func parseTopologyYAML(t *testing.T, content string) *Topology {
	t.Helper()
	path := filepath.Join(t.TempDir(), "topology.yaml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	topo, err := ParseTopologyFile(path)
	require.NoError(t, err)
	return topo
}

// LOCAL-047: global and per-node runtime_config merge at every level; the node wins.
func TestRuntimeConfig_NodeOverridesGlobalAtEveryLevel(t *testing.T) {
	topo := parseTopologyYAML(t, `
global:
  runtime_config:
    setParameter:
      enableTestCommands: 1
      logLevel: 1
    operationProfiling:
      mode: slowOp
mongod_servers:
  - host: localhost
    port: 30000
    runtime_config:
      setParameter:
        logLevel: 3
        ttlMonitorEnabled: false
  - host: localhost
    port: 30001
mongos_servers:
  - host: localhost
    port: 30002
    runtime_config:
      setParameter:
        logLevel: 2
config_servers:
  - host: localhost
    port: 30003
    replica_set: cfg
`)
	require.NoError(t, topo.Validate())

	assert.Equal(t, map[string]any{
		setParameterSection: map[string]any{
			"enableTestCommands": 1,
			"logLevel":           3,
			"ttlMonitorEnabled":  false,
		},
		"operationProfiling": map[string]any{"mode": "slowOp"},
	}, topo.Mongod[0].RuntimeConfig, "node values override global ones, other global keys survive")

	assert.Equal(t, topo.Global.RuntimeConfig, topo.Mongod[1].RuntimeConfig, "node without overrides inherits global")
	assert.Equal(t, 2, topo.Mongos[0].RuntimeConfig[setParameterSection].(map[string]any)["logLevel"])
	assert.Equal(t, 1, topo.Mongos[0].RuntimeConfig[setParameterSection].(map[string]any)["enableTestCommands"])
	assert.Equal(t, topo.Global.RuntimeConfig, topo.ConfigSvr[0].RuntimeConfig)

	assert.Equal(t, 1, topo.Global.RuntimeConfig[setParameterSection].(map[string]any)["logLevel"],
		"merging into a node must not change the global config")
}

// LOCAL-048: invalid runtime_config keys are rejected at validation, naming the key.
func TestRuntimeConfig_ValidationRejectsInvalidKeys(t *testing.T) {
	tests := []struct {
		name          string
		runtimeConfig map[string]any
		wantErr       string
		// mongosWantErr is set where a mongos node is refused for naming a
		// mongod-only section (LOCAL-049) before the key itself is looked at.
		mongosWantErr string
	}{
		{"unknown top-level section", map[string]any{"setParameters": map[string]any{"a": 1}}, "setParameters", ""},
		{"managed port", map[string]any{"net": map[string]any{"port": 1}}, "net.port", ""},
		{"managed dbPath", map[string]any{"storage": map[string]any{"dbPath": "/x"}}, "storage.dbPath", "storage is not a mongos"},
		{"managed replSetName", map[string]any{"replication": map[string]any{"replSetName": "x"}}, "replication.replSetName", "replication is not a mongos"},
		{"section holding managed keys replaced by a scalar", map[string]any{"net": "oops"}, "net", ""},
		{"bind to all interfaces", map[string]any{"net": map[string]any{"bindIpAll": true}}, "net.bindIpAll", ""},
		{"non-string key", map[string]any{setParameterSection: map[any]any{1: "x"}}, setParameterSection, ""},
		{"nested non-string key", map[string]any{"storage": map[string]any{"wiredTiger": map[any]any{1: "x"}}}, "storage.wiredTiger", "storage is not a mongos"},
		{"null value", map[string]any{"net": map[string]any{"tls": nil}}, "net.tls", ""},
		{"null value in a list", map[string]any{setParameterSection: map[string]any{"a": []any{nil}}}, "setParameter.a", ""},
		{"merge key", map[string]any{"net": map[string]any{"<<": map[string]any{"maxIncomingConnections": 1}}}, "net.<<", ""},
		{"section that must be a mapping", map[string]any{setParameterSection: "enableTestCommands"}, setParameterSection, ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			scopes := map[string]*Topology{
				"global": {
					Global: GlobalConfig{RuntimeConfig: tt.runtimeConfig},
					Mongod: []MongodNode{{Host: "localhost", Port: runtimeConfigTestPort}},
				},
				"mongod": {Mongod: []MongodNode{{Host: "localhost", Port: runtimeConfigTestPort, RuntimeConfig: tt.runtimeConfig}}},
				"mongos": {Mongos: []MongosNode{{Host: "localhost", Port: runtimeConfigTestPort, RuntimeConfig: tt.runtimeConfig}}},
				"config server": {ConfigSvr: []ConfigNode{{
					Host: "localhost", Port: runtimeConfigTestPort, ReplicaSet: "cfg", RuntimeConfig: tt.runtimeConfig,
				}}},
			}
			for scope, topo := range scopes {
				err := topo.Validate()
				require.Error(t, err, scope)
				assert.Contains(t, err.Error(), "runtime_config", scope)
				wantErr := tt.wantErr
				if scope == "mongos" && tt.mongosWantErr != "" {
					wantErr = tt.mongosWantErr
				}
				assert.Contains(t, err.Error(), wantErr, scope)
			}
		})
	}
}

// LOCAL-048: settings mup does not manage pass validation.
func TestRuntimeConfig_ValidationAcceptsUnmanagedKeys(t *testing.T) {
	topo := &Topology{Mongod: []MongodNode{{
		Host: "localhost", Port: runtimeConfigTestPort,
		RuntimeConfig: map[string]any{
			setParameterSection: map[string]any{"enableTestCommands": 1},
			"net":               map[string]any{"maxIncomingConnections": 100},
			"storage":           map[string]any{"wiredTiger": map[string]any{"engineConfig": map[string]any{"cacheSizeGB": 2}}},
		},
	}}}
	assert.NoError(t, topo.Validate())
}

// LOCAL-048: every key mup manages is rejected.
func TestRuntimeConfig_ValidationRejectsEveryManagedKey(t *testing.T) {
	managed := []string{
		"net.port", "net.bindIp", "net.bindIpAll", "storage.dbPath", "systemLog.path", "systemLog.destination",
		"processManagement.fork", "processManagement.pidFilePath", "replication.replSetName",
		"sharding.clusterRole", "sharding.configDB",
	}
	for _, path := range managed {
		section, key, found := strings.Cut(path, ".")
		require.True(t, found)
		err := ValidateRuntimeConfig(map[string]any{section: map[string]any{key: "x"}}, NodeKindMongod)
		require.Error(t, err, path)
		assert.Contains(t, err.Error(), path)
	}
}

// LOCAL-049: sections only mongod accepts are not handed down to mongos nodes.
func TestRuntimeConfig_MongosDoesNotInheritMongodOnlySections(t *testing.T) {
	topo := parseTopologyYAML(t, `
global:
  runtime_config:
    setParameter:
      enableTestCommands: 1
    storage:
      wiredTiger:
        engineConfig:
          cacheSizeGB: 2
    replication:
      oplogSizeMB: 100
mongod_servers:
  - host: localhost
    port: 30000
    replica_set: shard1
mongos_servers:
  - host: localhost
    port: 30002
config_servers:
  - host: localhost
    port: 30003
    replica_set: cfg
`)
	require.NoError(t, topo.Validate())

	assert.Equal(t, map[string]any{setParameterSection: map[string]any{"enableTestCommands": 1}},
		topo.Mongos[0].RuntimeConfig)
	assert.Equal(t, topo.Global.RuntimeConfig, topo.Mongod[0].RuntimeConfig)
	assert.Equal(t, topo.Global.RuntimeConfig, topo.ConfigSvr[0].RuntimeConfig)
}

// LOCAL-049: a mongos node that names a mongod-only section itself is rejected.
func TestRuntimeConfig_MongosRejectsMongodOnlySections(t *testing.T) {
	for _, section := range []string{"storage", "replication", "snmp"} {
		runtimeConfig := map[string]any{section: map[string]any{"x": 1}}

		mongos := &Topology{Mongos: []MongosNode{{Host: "localhost", Port: runtimeConfigTestPort, RuntimeConfig: runtimeConfig}}}
		err := mongos.Validate()
		require.Error(t, err, section)
		assert.Contains(t, err.Error(), section)
		assert.Contains(t, err.Error(), NodeKindMongos.String())

		mongod := &Topology{Mongod: []MongodNode{{Host: "localhost", Port: runtimeConfigTestPort, RuntimeConfig: runtimeConfig}}}
		assert.NoError(t, mongod.Validate(), section)
	}
}
