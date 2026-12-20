package importplan

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ParseCompose parses a Docker Compose YAML document into a normalized plan.
func ParseCompose(data []byte) (*Plan, error) {
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("compose: parse yaml: %w", err)
	}
	if len(root) == 0 {
		return nil, errors.New("compose: document is empty")
	}
	rawServices, ok := asStringMap(root["services"])
	if !ok || len(rawServices) == 0 {
		return nil, errors.New("compose: services are required")
	}
	plan := newPlan(SourceCompose, "")
	for _, name := range sortedMapKeys(rawServices) {
		raw, ok := asStringMap(rawServices[name])
		if !ok {
			plan.addError("service %s: definition must be a mapping", name)
			continue
		}
		image := stringValue(raw["image"])
		build, context, dockerfile := parseComposeBuild(raw["build"])
		if image == "" && !build {
			plan.addError("service %s: image or build is required", name)
			continue
		}
		service := Service{
			Name:          name,
			Image:         image,
			Build:         build,
			BuildContext:  context,
			Dockerfile:    dockerfile,
			ContainerPort: composeContainerPort(raw),
			EnvKeys:       composeEnvKeys(raw["environment"]),
			Volumes:       composeVolumes(raw["volumes"]),
			CapAdd:        normalizeCapAdd("service "+name, raw["cap_add"], plan),
		}
		service.MemoryMB, service.CPUs = composeLimits(raw)
		if boolValue(raw["privileged"]) {
			plan.addWarning("service %s: privileged mode is not supported and will be dropped", name)
		}
		if build && image == "" {
			plan.addWarning("service %s: local build context is recorded, but connect a Git repository before deploying", name)
		}
		plan.Services = append(plan.Services, service)
	}
	plan.normalize()
	return plan, nil
}

func parseComposeBuild(raw any) (bool, string, string) {
	switch value := raw.(type) {
	case string:
		value = strings.TrimSpace(value)
		if value == "" {
			return false, "", ""
		}
		return true, value, "Dockerfile"
	case map[string]any:
		ctx := stringValue(value["context"])
		dockerfile := stringValue(value["dockerfile"])
		if dockerfile == "" {
			dockerfile = "Dockerfile"
		}
		return true, ctx, dockerfile
	default:
		return false, "", ""
	}
}

func composeEnvKeys(raw any) []string {
	var keys []string
	switch value := raw.(type) {
	case map[string]any:
		for key := range value {
			if strings.TrimSpace(key) != "" {
				keys = append(keys, strings.TrimSpace(key))
			}
		}
	case []any:
		for _, item := range value {
			key, _, _ := strings.Cut(stringValue(item), "=")
			key = strings.TrimSpace(key)
			if key != "" {
				keys = append(keys, key)
			}
		}
	}
	return sortedUnique(keys)
}

func composeVolumes(raw any) []string {
	items, ok := raw.([]any)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		switch value := item.(type) {
		case string:
			if strings.TrimSpace(value) != "" {
				out = append(out, strings.TrimSpace(value))
			}
		case map[string]any:
			source := stringValue(value["source"])
			target := stringValue(value["target"])
			if target != "" {
				if source != "" {
					out = append(out, source+":"+target)
				} else {
					out = append(out, target)
				}
			}
		}
	}
	return uniqueStrings(out)
}

func composeContainerPort(raw map[string]any) int {
	ports, ok := raw["ports"].([]any)
	if !ok {
		return 0
	}
	for _, item := range ports {
		port := 0
		switch value := item.(type) {
		case string:
			port = parsePortString(value)
		case map[string]any:
			port = intValue(value["target"])
		}
		if port > 0 {
			return port
		}
	}
	return 0
}

func parsePortString(raw string) int {
	value := strings.TrimSpace(raw)
	if i := strings.IndexAny(value, "/"); i >= 0 {
		value = value[:i]
	}
	parts := strings.Split(value, ":")
	port, _ := strconv.Atoi(strings.TrimSpace(parts[len(parts)-1]))
	if port < 1 || port > 65535 {
		return 0
	}
	return port
}

func composeLimits(raw map[string]any) (int64, float64) {
	var memory int64
	var cpus float64
	if deploy, ok := asStringMap(raw["deploy"]); ok {
		if resources, ok := asStringMap(deploy["resources"]); ok {
			if limits, ok := asStringMap(resources["limits"]); ok {
				memory = parseMemoryMB(limits["memory"])
				cpus = parseCPUFloat(limits["cpus"])
			}
		}
	}
	if memory == 0 {
		memory = parseMemoryMB(raw["mem_limit"])
	}
	if cpus == 0 {
		cpus = parseCPUFloat(raw["cpus"])
	}
	return memory, cpus
}

func parseMemoryMB(raw any) int64 {
	switch value := raw.(type) {
	case int:
		return int64(value)
	case int64:
		return value
	case float64:
		return int64(value)
	case string:
		text := strings.ToLower(strings.TrimSpace(value))
		if text == "" {
			return 0
		}
		multiplier := float64(1)
		for _, unit := range []struct {
			suffix string
			factor float64
		}{
			{"gb", 1 << 30}, {"mb", 1 << 20}, {"kb", 1 << 10},
			{"g", 1 << 30}, {"m", 1 << 20}, {"k", 1 << 10}, {"b", 1},
		} {
			if strings.HasSuffix(text, unit.suffix) {
				multiplier = unit.factor
				text = strings.TrimSuffix(text, unit.suffix)
				break
			}
		}
		number, err := strconv.ParseFloat(strings.TrimSpace(text), 64)
		if err != nil {
			return 0
		}
		return int64(number*multiplier) >> 20
	}
	return 0
}

func parseCPUFloat(raw any) float64 {
	switch value := raw.(type) {
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case float64:
		return value
	case string:
		number, _ := strconv.ParseFloat(strings.TrimSpace(value), 64)
		return number
	}
	return 0
}

func boolValue(raw any) bool {
	switch value := raw.(type) {
	case bool:
		return value
	case string:
		parsed, _ := strconv.ParseBool(strings.TrimSpace(value))
		return parsed
	case int:
		return value != 0
	case int64:
		return value != 0
	case float64:
		return value != 0
	}
	return false
}

func intValue(raw any) int {
	switch value := raw.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(value))
		return parsed
	}
	return 0
}

func asStringMap(raw any) (map[string]any, bool) {
	value, ok := raw.(map[string]any)
	return value, ok
}

func sortedMapKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}
