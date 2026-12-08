package topology

import (
	"fmt"
	"sort"

	"github.com/zph/mup/pkg/template"
)

const (
	runtimeConfigPathSeparator = "."
	// yamlMergeKey would be written back as a YAML merge, which mongod rejects.
	yamlMergeKey = "<<"
)

// NodeKind tells apart the two processes mup writes config files for. Config
// servers are mongod processes.
type NodeKind int

const (
	NodeKindMongod NodeKind = iota
	NodeKindMongos
)

func (k NodeKind) String() string {
	switch k {
	case NodeKindMongod:
		return "mongod"
	case NodeKindMongos:
		return "mongos"
	default:
		return fmt.Sprintf("NodeKind(%d)", int(k))
	}
}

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

// mongodOnlySections are sections mongos refuses to start with.
var mongodOnlySections = map[string]bool{
	"replication": true,
	"snmp":        true,
	"storage":     true,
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

// nodeRuntimeConfig lays a node's runtime_config over the global one, leaving
// out global sections the node's process does not accept.
// LOCAL-047, LOCAL-049
func (t *Topology) nodeRuntimeConfig(node map[string]any, kind NodeKind) map[string]any {
	if t.Global.RuntimeConfig == nil {
		return node
	}
	inherited := t.Global.RuntimeConfig
	if kind == NodeKindMongos {
		inherited = make(map[string]any, len(t.Global.RuntimeConfig))
		for section, value := range t.Global.RuntimeConfig {
			if !mongodOnlySections[section] {
				inherited[section] = value
			}
		}
	}
	return template.MergeConfigMaps(inherited, node)
}

// ValidateRuntimeConfigs checks the global runtime_config and every node's.
// LOCAL-048, LOCAL-049
func (t *Topology) ValidateRuntimeConfigs() error {
	if err := ValidateRuntimeConfig(t.Global.RuntimeConfig, NodeKindMongod); err != nil {
		return fmt.Errorf("global runtime_config: %w", err)
	}
	for _, node := range t.Mongod {
		if err := ValidateRuntimeConfig(node.RuntimeConfig, NodeKindMongod); err != nil {
			return fmt.Errorf("mongod node %s:%d runtime_config: %w", node.Host, node.Port, err)
		}
	}
	for _, node := range t.Mongos {
		if err := ValidateRuntimeConfig(node.RuntimeConfig, NodeKindMongos); err != nil {
			return fmt.Errorf("mongos node %s:%d runtime_config: %w", node.Host, node.Port, err)
		}
	}
	for _, node := range t.ConfigSvr {
		if err := ValidateRuntimeConfig(node.RuntimeConfig, NodeKindMongod); err != nil {
			return fmt.Errorf("config server node %s:%d runtime_config: %w", node.Host, node.Port, err)
		}
	}
	return nil
}

// ValidateRuntimeConfig rejects a runtime_config that names a section the
// node's process does not have, is not made of string-keyed mappings, holds a
// null or a YAML merge key, or sets a key mup manages.
// LOCAL-048, LOCAL-049
func ValidateRuntimeConfig(config map[string]any, kind NodeKind) error {
	for _, section := range sortedKeys(config) {
		if !runtimeConfigSections[section] {
			return fmt.Errorf("%s is not a MongoDB configuration section", section)
		}
		if kind == NodeKindMongos && mongodOnlySections[section] {
			return fmt.Errorf("%s is not a %s configuration section", section, kind)
		}
		values, ok := config[section].(map[string]any)
		if !ok {
			return fmt.Errorf("%s must be a mapping with string keys", section)
		}
		if err := validateMapping(section, values); err != nil {
			return err
		}
	}
	return nil
}

func validateMapping(prefix string, values map[string]any) error {
	for _, key := range sortedKeys(values) {
		path := prefix + runtimeConfigPathSeparator + key
		if key == yamlMergeKey {
			return fmt.Errorf("%s is a YAML merge key, which a MongoDB configuration file cannot hold", path)
		}
		if managedConfigKeys[path] {
			return fmt.Errorf("%s is managed by mup and cannot be overridden", path)
		}
		if err := validateValue(path, values[key]); err != nil {
			return err
		}
	}
	return nil
}

func validateValue(path string, value any) error {
	switch typed := value.(type) {
	case nil:
		return fmt.Errorf("%s must not be null", path)
	case map[string]any:
		return validateMapping(path, typed)
	case map[any]any:
		return fmt.Errorf("%s must use string keys", path)
	case []any:
		for _, item := range typed {
			if err := validateValue(path, item); err != nil {
				return err
			}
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
