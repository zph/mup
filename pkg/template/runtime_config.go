package template

import (
	"bytes"
	"fmt"
	"math"

	"gopkg.in/yaml.v3"
)

const renderedConfigIndent = 2

// ApplyRuntimeConfig merges a node's runtime_config into a rendered MongoDB
// config file. Mappings merge key by key at every level; any other value
// replaces what was rendered. Settings the overrides do not touch keep the
// text the template gave them, and with no overrides the rendered bytes are
// returned unchanged.
// LOCAL-046
func ApplyRuntimeConfig(rendered []byte, overrides map[string]any) ([]byte, error) {
	if len(overrides) == 0 {
		return rendered, nil
	}

	var document yaml.Node
	if err := yaml.Unmarshal(rendered, &document); err != nil {
		return nil, fmt.Errorf("decode rendered config: %w", err)
	}
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || document.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("rendered config is not a YAML mapping")
	}

	var overrideNode yaml.Node
	if err := overrideNode.Encode(normalizeNumbers(MergeConfigMaps(nil, overrides))); err != nil {
		return nil, fmt.Errorf("encode runtime_config: %w", err)
	}
	mergeMappingNodes(document.Content[0], &overrideNode)

	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(renderedConfigIndent)
	if err := encoder.Encode(&document); err != nil {
		return nil, fmt.Errorf("encode merged config: %w", err)
	}
	if err := encoder.Close(); err != nil {
		return nil, fmt.Errorf("encode merged config: %w", err)
	}
	return buf.Bytes(), nil
}

// mergeMappingNodes lays the overrides mapping over base in place. A mapping
// node's Content alternates key and value nodes.
func mergeMappingNodes(base, overrides *yaml.Node) {
	const pairWidth = 2
	for i := 0; i+1 < len(overrides.Content); i += pairWidth {
		key, value := overrides.Content[i], overrides.Content[i+1]
		existing := -1
		for j := 0; j+1 < len(base.Content); j += pairWidth {
			if base.Content[j].Value == key.Value {
				existing = j + 1
				break
			}
		}
		switch {
		case existing < 0:
			base.Content = append(base.Content, key, value)
		case base.Content[existing].Kind == yaml.MappingNode && value.Kind == yaml.MappingNode:
			mergeMappingNodes(base.Content[existing], value)
		default:
			base.Content[existing] = value
		}
	}
}

// MergeConfigMaps returns a new map holding base with overrides laid on top.
// Where both hold a mapping under the same key the two are merged recursively;
// otherwise the override wins. Neither argument is modified.
// LOCAL-046, LOCAL-047
func MergeConfigMaps(base, overrides map[string]any) map[string]any {
	merged := make(map[string]any, len(base)+len(overrides))
	for key, value := range base {
		merged[key] = cloneConfigValue(value)
	}
	for key, value := range overrides {
		overrideMap, overrideIsMap := value.(map[string]any)
		baseMap, baseIsMap := merged[key].(map[string]any)
		if overrideIsMap && baseIsMap {
			merged[key] = MergeConfigMaps(baseMap, overrideMap)
			continue
		}
		merged[key] = cloneConfigValue(value)
	}
	return merged
}

func cloneConfigValue(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		return MergeConfigMaps(typed, nil)
	case []any:
		cloned := make([]any, len(typed))
		for i, item := range typed {
			cloned[i] = cloneConfigValue(item)
		}
		return cloned
	default:
		return value
	}
}

// normalizeNumbers turns whole float64 values into integers. A plan saved as
// JSON hands every number back as float64, and mongod rejects "1.0" for
// integer settings.
func normalizeNumbers(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, item := range typed {
			typed[key] = normalizeNumbers(item)
		}
		return typed
	case []any:
		for i, item := range typed {
			typed[i] = normalizeNumbers(item)
		}
		return typed
	case float64:
		if typed == math.Trunc(typed) && typed >= math.MinInt64 && typed < math.MaxInt64 {
			return int64(typed)
		}
		return typed
	default:
		return value
	}
}
