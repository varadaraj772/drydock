package importplan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// ParseCoolify parses a Coolify JSON or YAML export into a normalized plan.
func ParseCoolify(data []byte) (*Plan, error) {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 {
		return nil, errors.New("coolify: document is empty")
	}
	var raw any
	if trimmed[0] == '{' || trimmed[0] == '[' {
		decoder := json.NewDecoder(bytes.NewReader(trimmed))
		decoder.UseNumber()
		if err := decoder.Decode(&raw); err != nil {
			return nil, fmt.Errorf("coolify: parse json: %w", err)
		}
	} else if err := yaml.Unmarshal(trimmed, &raw); err != nil {
		return nil, fmt.Errorf("coolify: parse yaml: %w", err)
	}
	raw = normalizeYAML(raw)
	plan := newPlan(SourceCoolify, "")
	switch value := raw.(type) {
	case []any:
		processCoolifyList(plan, value)
	case map[string]any:
		processCoolifyTopMap(plan, value)
	default:
		return nil, errors.New("coolify: export must be a JSON object, YAML mapping or list")
	}
	if len(plan.Services) == 0 && len(plan.Errors) == 0 && len(plan.Warnings) == 0 {
		plan.addError("coolify: no applications found")
	}
	plan.normalize()
	return plan, nil
}

func normalizeYAML(raw any) any {
	switch value := raw.(type) {
	case map[string]any:
		for key, item := range value {
			value[key] = normalizeYAML(item)
		}
		return value
	case map[any]any:
		out := make(map[string]any, len(value))
		for key, item := range value {
			out[stringValue(key)] = normalizeYAML(item)
		}
		return out
	case []any:
		for i := range value {
			value[i] = normalizeYAML(value[i])
		}
		return value
	default:
		return value
	}
}

func processCoolifyTopMap(plan *Plan, top map[string]any) {
	processed := false
	for _, key := range []string{"applications", "apps"} {
		if raw, ok := top[key]; ok {
			processed = true
			for _, item := range mapList(raw) {
				processCoolifyApp(plan, item)
			}
		}
	}
	for _, key := range []string{"databases", "addons"} {
		if raw, ok := top[key]; ok {
			processed = true
			for _, item := range mapList(raw) {
				processCoolifyAddon(plan, item)
			}
		}
	}
	if raw, ok := top["services"]; ok {
		processed = true
		for _, item := range mapList(raw) {
			processCoolifyService(plan, item)
		}
	}
	if raw, ok := top["data"]; ok && !processed {
		processed = true
		switch value := raw.(type) {
		case []any:
			processCoolifyList(plan, value)
		case map[string]any:
			processCoolifyTopMap(plan, value)
		}
	}
	if !processed {
		if looksLikeCoolifyApp(top) {
			processCoolifyApp(plan, top)
		} else {
			for _, key := range sortedMapKeys(top) {
				if item, ok := asStringMap(top[key]); ok {
					if looksLikeCoolifyApp(item) {
						processCoolifyApp(plan, item)
					} else {
						plan.addWarning("coolify: unsupported add-on or resource %q requires manual migration", key)
					}
				}
			}
			if len(plan.Services) == 0 && len(plan.Warnings) == 0 {
				plan.addError("coolify: no applications found")
			}
		}
	}
}

func processCoolifyList(plan *Plan, items []any) {
	for _, raw := range items {
		item, ok := asStringMap(raw)
		if !ok {
			plan.addWarning("coolify: skipped non-mapping export entry")
			continue
		}
		kind := strings.ToLower(firstString(item, "type", "kind", "resource_type"))
		if strings.Contains(kind, "database") || item["database_type"] != nil || item["engine"] != nil {
			processCoolifyAddon(plan, item)
			continue
		}
		if strings.Contains(kind, "service") && !looksLikeCoolifyApp(item) {
			processCoolifyService(plan, item)
			continue
		}
		if looksLikeCoolifyApp(item) {
			processCoolifyApp(plan, item)
			continue
		}
		name := firstString(item, "name", "uuid", "id")
		if name == "" {
			name = "unknown"
		}
		plan.addWarning("coolify: unsupported add-on or resource %q requires manual migration", name)
	}
}

func processCoolifyService(plan *Plan, item map[string]any) {
	if looksLikeCoolifyApp(item) {
		processCoolifyApp(plan, item)
		return
	}
	if item["database_type"] != nil || item["engine"] != nil {
		processCoolifyAddon(plan, item)
		return
	}
	name := firstString(item, "name", "uuid", "id")
	if name == "" {
		name = "unknown"
	}
	plan.addWarning("coolify: unsupported add-on or service %q requires manual migration", name)
}

func looksLikeCoolifyApp(item map[string]any) bool {
	for _, key := range []string{
		"docker_image", "image", "image_name", "docker_compose_raw",
		"docker_compose", "compose", "fqdn", "domains", "domain",
	} {
		if _, ok := item[key]; ok {
			return true
		}
	}
	return false
}

func processCoolifyApp(plan *Plan, item map[string]any) {
	name := firstString(item, "name", "uuid", "id")
	if name == "" {
		name = fmt.Sprintf("app-%d", len(plan.Services)+1)
		plan.addWarning("coolify: application without a name was assigned %s", name)
	}
	domains := collectDomains(item)
	envKeys := collectEnvKeys(item, "environment", "env", "environment_variables", "env_vars")
	volumes := collectVolumes(item, "volumes", "persistent_storages", "storage")
	capAdd := normalizeCapAdd("application "+name, item["cap_add"], plan)
	if boolValue(item["privileged"]) {
		plan.addWarning("application %s: privileged mode is not supported and will be dropped", name)
	}
	composeRaw, hasCompose := firstValue(item, "docker_compose_raw", "docker_compose", "compose")
	if hasCompose && composeRaw != nil {
		var composeData []byte
		switch value := composeRaw.(type) {
		case string:
			composeData = []byte(value)
		case map[string]any:
			data, err := yaml.Marshal(value)
			if err != nil {
				plan.addError("application %s: invalid embedded compose definition", name)
				return
			}
			composeData = data
		default:
			plan.addError("application %s: invalid embedded compose definition", name)
			return
		}
		nested, err := ParseCompose(composeData)
		if err != nil || nested == nil || len(nested.Services) == 0 {
			plan.addError("application %s: invalid embedded compose definition", name)
			return
		}
		for i := range nested.Services {
			svc := nested.Services[i]
			if len(nested.Services) == 1 {
				svc.Name = name
			} else {
				svc.Name = name + "-" + svc.Name
			}
			svc.Domains = append(svc.Domains, domains...)
			svc.EnvKeys = append(svc.EnvKeys, envKeys...)
			svc.Volumes = append(svc.Volumes, volumes...)
			if len(nested.Services) == 1 {
				svc.CapAdd = append(svc.CapAdd, capAdd...)
			}
			plan.Services = append(plan.Services, svc)
		}
		plan.Errors = append(plan.Errors, nested.Errors...)
		plan.Warnings = append(plan.Warnings, nested.Warnings...)
		return
	}

	image := firstString(item, "docker_image", "image", "image_ref")
	if image == "" {
		imageName := firstString(item, "image_name", "docker_image_name")
		imageTag := firstString(item, "image_tag")
		if imageName != "" {
			image = imageName
			if imageTag != "" {
				image += ":" + imageTag
			}
		}
	}
	dockerfile := firstString(item, "dockerfile", "dockerfile_location")
	buildContext := firstString(item, "build_context", "base_directory")
	gitRepo := firstString(item, "git_repository", "git_repo", "repository")
	build := dockerfile != "" || buildContext != "" || gitRepo != ""
	if image == "" && !build {
		plan.addError("application %s: no image or compose definition found", name)
		return
	}
	service := Service{
		Name:          name,
		Image:         image,
		Build:         build,
		BuildContext:  buildContext,
		Dockerfile:    dockerfile,
		Domains:       domains,
		EnvKeys:       envKeys,
		Volumes:       volumes,
		CapAdd:        capAdd,
		ContainerPort: intValue(firstValueOrNil(item, "port", "container_port")),
		MemoryMB:      parseMemoryMB(firstValueOrNil(item, "memory_mb", "memory_limit_mb")),
		CPUs:          parseCPUFloat(firstValueOrNil(item, "cpu_cores", "cpus")),
	}
	if dockerfile == "" && build {
		service.Dockerfile = "Dockerfile"
	}
	plan.Services = append(plan.Services, service)
}

func processCoolifyAddon(plan *Plan, item map[string]any) {
	engine := strings.ToLower(firstString(item, "engine", "type", "database_type", "service_type", "kind"))
	name := firstString(item, "name", "uuid", "id")
	if name == "" {
		name = engine
	}
	if name == "" {
		name = fmt.Sprintf("addon-%d", len(plan.Services)+1)
	}
	switch engine {
	case "postgres", "postgresql":
		engine = "postgres"
	case "mongo", "mongodb":
		engine = "mongodb"
	case "redis", "valkey":
		engine = "redis"
	default:
		label := engine
		if label == "" {
			label = "unknown"
		}
		plan.addWarning("coolify: unsupported add-on %q (%s) requires manual migration", label, name)
		return
	}
	image := firstString(item, "image", "docker_image")
	service := Service{
		Name:       name,
		SourceType: "image",
		Image:      image,
		EnvKeys:    collectEnvKeys(item, "environment", "env", "environment_variables", "env_vars"),
		Volumes:    collectVolumes(item, "volumes", "persistent_storages", "storage"),
	}
	plan.Services = append(plan.Services, service)
}

func collectDomains(item map[string]any) []string {
	var out []string
	for _, key := range []string{"domains", "fqdn", "url", "urls", "domain"} {
		if raw, ok := item[key]; ok {
			out = append(out, domainsFromValue(raw)...)
		}
	}
	return sortedUnique(out)
}

func domainsFromValue(raw any) []string {
	switch value := raw.(type) {
	case string:
		return splitDomains(value)
	case []any:
		var out []string
		for _, item := range value {
			out = append(out, domainsFromValue(item)...)
		}
		return out
	case map[string]any:
		var out []string
		for _, key := range []string{"domain", "fqdn", "url"} {
			if v, ok := value[key]; ok {
				out = append(out, domainsFromValue(v)...)
			}
		}
		return out
	}
	return nil
}

func collectEnvKeys(item map[string]any, keys ...string) []string {
	var out []string
	for _, key := range keys {
		raw, ok := item[key]
		if !ok {
			continue
		}
		switch value := raw.(type) {
		case map[string]any:
			for envKey := range value {
				if strings.TrimSpace(envKey) != "" {
					out = append(out, strings.TrimSpace(envKey))
				}
			}
		case []any:
			for _, entry := range value {
				switch env := entry.(type) {
				case string:
					envKey, _, _ := strings.Cut(env, "=")
					if strings.TrimSpace(envKey) != "" {
						out = append(out, strings.TrimSpace(envKey))
					}
				case map[string]any:
					envKey := firstString(env, "key", "name")
					if envKey != "" {
						out = append(out, envKey)
					}
				}
			}
		}
	}
	return sortedUnique(out)
}

func collectVolumes(item map[string]any, keys ...string) []string {
	var out []string
	for _, key := range keys {
		raw, ok := item[key]
		if !ok {
			continue
		}
		items, ok := raw.([]any)
		if !ok {
			if value := stringValue(raw); value != "" {
				out = append(out, value)
			}
			continue
		}
		for _, entry := range items {
			switch value := entry.(type) {
			case string:
				if strings.TrimSpace(value) != "" {
					out = append(out, strings.TrimSpace(value))
				}
			case map[string]any:
				source := firstString(value, "source", "host_path", "name")
				target := firstString(value, "target", "mount_path", "container_path")
				if target != "" {
					if source != "" {
						out = append(out, source+":"+target)
					} else {
						out = append(out, target)
					}
				} else if source != "" {
					out = append(out, source)
				}
			}
		}
	}
	return uniqueStrings(out)
}

func firstString(item map[string]any, keys ...string) string {
	for _, key := range keys {
		if raw, ok := item[key]; ok {
			if value := stringValue(raw); value != "" {
				return value
			}
		}
	}
	return ""
}

func firstValue(item map[string]any, keys ...string) (any, bool) {
	for _, key := range keys {
		if raw, ok := item[key]; ok && raw != nil {
			return raw, true
		}
	}
	return nil, false
}

func firstValueOrNil(item map[string]any, keys ...string) any {
	value, _ := firstValue(item, keys...)
	return value
}

func mapList(raw any) []map[string]any {
	var out []map[string]any
	switch value := raw.(type) {
	case []any:
		for _, item := range value {
			if mapped, ok := asStringMap(item); ok {
				out = append(out, mapped)
			}
		}
	case map[string]any:
		for _, key := range sortedMapKeys(value) {
			if mapped, ok := asStringMap(value[key]); ok {
				out = append(out, mapped)
			}
		}
	}
	return out
}
