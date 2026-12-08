package topology

import (
	"fmt"
	"sort"

	"github.com/zph/mup/pkg/template"
)

const runtimeConfigPathSeparator = "."

// runtimeConfigSections are the top-level sections of a MongoDB configuration
// file that runtime_config may set.
var runtimeConfigSections = map[string]bool{
	"auditLog":           true,
	"cloud":              true,
	"net":                true,
	"operationProfiling": true,
	"processManagement":  true,
	"replication":        true,
	"security":           true,
	"setParameter":       true,
	"sharding":           true,
	"snmp":               true,
	"storage":            true,
	"systemLog":          true,
}

// managedConfigKeys are the settings mup derives from the topology and the
// cluster layout. Overriding them would break the deployment mup manages.
var managedConfigKeys = map[string]bool{
	"net.port":                      true,
	"net.bindIp":                    true,
	"net.bindIpAll":                 true,
	"storage.dbPath":                true,
	"systemLog.path":                true,
	"systemLog.destination":         true,
	"processManagement.fork":        true,
	"processManagement.pidFilePath": true,
	"replication.replSetName":       true,
	"sharding.clusterRole":          true,
	"sharding.configDB":             true,
}

// nodeRuntimeConfig lays a node's runtime_config over the global one.
// LOCAL-047
func (t *Topology) nodeRuntimeConfig(node map[string]any) map[string]any {
	if t.Global.RuntimeConfig == nil {
		return node
	}
	return template.MergeConfigMaps(t.Global.RuntimeConfig, node)
}

// validateRuntimeConfigs checks the global runtime_config and every node's.
// LOCAL-048
func (t *Topology) validateRuntimeConfigs() error {
	if err := ValidateRuntimeConfig(t.Global.RuntimeConfig); err != nil {
		return fmt.Errorf("global runtime_config: %w", err)
	}
	for _, node := range t.Mongod {
		if err := ValidateRuntimeConfig(node.RuntimeConfig); err != nil {
			return fmt.Errorf("mongod node %s:%d runtime_config: %w", node.Host, node.Port, err)
		}
	}
	for _, node := range t.Mongos {
		if err := ValidateRuntimeConfig(node.RuntimeConfig); err != nil {
			return fmt.Errorf("mongos node %s:%d runtime_config: %w", node.Host, node.Port, err)
		}
	}
	for _, node := range t.ConfigSvr {
		if err := ValidateRuntimeConfig(node.RuntimeConfig); err != nil {
			return fmt.Errorf("config server node %s:%d runtime_config: %w", node.Host, node.Port, err)
		}
	}
	return nil
}

// ValidateRuntimeConfig rejects a runtime_config that names an unknown
// section, is not made of string-keyed mappings, or sets a key mup manages.
// LOCAL-048
func ValidateRuntimeConfig(config map[string]any) error {
	for _, section := range sortedKeys(config) {
		if !runtimeConfigSections[section] {
			return fmt.Errorf("%s is not a MongoDB configuration section", section)
		}
		values, ok := config[section].(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be a mapping with string keys", section)
		}
		if err := validateUnmanaged(section, values); err != nil {
			return err
		}
	}
	return nil
}

func validateUnmanaged(prefix string, values map[string]any) error {
	for _, key := range sortedKeys(values) {
		path := prefix + runtimeConfigPathSeparator + key
		if managedConfigKeys[path] {
			return fmt.Errorf("%s is managed by mup and cannot be overridden", path)
		}
		switch child := values[key].(type) {
		case map[string]any:
			if err := validateUnmanaged(path, child); err != nil {
				return err
			}
		case map[any]any:
			return fmt.Errorf("%s must use string keys", path)
		}
	}
	return nil
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
