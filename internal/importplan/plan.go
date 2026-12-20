// Package importplan provides read-only, normalized migration plans for
// Docker Compose, Dokku and Coolify inputs. Parsers never mutate SQLite,
// Docker or Caddy and never include environment values in their output.
package importplan

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
)

const (
	SourceCompose = "compose"
	SourceDokku   = "dokku"
	SourceCoolify = "coolify"
)

var allowedCapAdd = map[string]struct{}{
	"CHOWN":            {},
	"NET_BIND_SERVICE": {},
	"SETGID":           {},
	"SETUID":           {},
}

// Service is one normalized application or add-on candidate.
type Service struct {
	Name          string   `json:"name"`
	SourceType    string   `json:"source_type,omitempty"`
	Image         string   `json:"image,omitempty"`
	Build         bool     `json:"build,omitempty"`
	BuildContext  string   `json:"build_context,omitempty"`
	Dockerfile    string   `json:"dockerfile,omitempty"`
	Domains       []string `json:"domains,omitempty"`
	ContainerPort int      `json:"container_port,omitempty"`
	EnvKeys       []string `json:"env_keys,omitempty"`
	Volumes       []string `json:"volumes,omitempty"`
	CapAdd        []string `json:"cap_add,omitempty"`
	MemoryMB      int64    `json:"memory_mb,omitempty"`
	CPUs          float64  `json:"cpus,omitempty"`

	// dokkuMetadata records whether a Dokku app had any migration metadata.
	// It is intentionally unexported so dry-run JSON output is unchanged.
	dokkuMetadata bool
}

// Plan is the normalized, secret-free result of parsing an import source.
// Errors are migration blockers; warnings are non-blocking migration notes.
type Plan struct {
	Source   string    `json:"source"`
	Path     string    `json:"path,omitempty"`
	Services []Service `json:"services"`
	Errors   []string  `json:"errors"`
	Warnings []string  `json:"warnings"`
}

// Load reads path using the selected normalized importer. It is read-only.
func Load(source, path string) (*Plan, error) {
	kind := strings.ToLower(strings.TrimSpace(source))
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("importplan: path is required")
	}
	switch kind {
	case SourceCompose:
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("compose: read %s: %w", path, err)
		}
		plan, err := ParseCompose(data)
		if plan != nil {
			plan.Source = SourceCompose
			plan.Path = path
		}
		return plan, err
	case SourceDokku:
		return ParseDokku(path)
	case SourceCoolify:
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("coolify: read %s: %w", path, err)
		}
		plan, err := ParseCoolify(data)
		if plan != nil {
			plan.Source = SourceCoolify
			plan.Path = path
		}
		return plan, err
	default:
		return nil, fmt.Errorf("importplan: unsupported source %q; expected compose, dokku or coolify", source)
	}
}

func newPlan(source, path string) *Plan {
	return &Plan{
		Source:   source,
		Path:     path,
		Services: []Service{},
		Errors:   []string{},
		Warnings: []string{},
	}
}

func (p *Plan) addError(format string, args ...any) {
	p.Errors = append(p.Errors, fmt.Sprintf(format, args...))
}

func (p *Plan) addWarning(format string, args ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, args...))
}

func (p *Plan) normalize() {
	if p.Services == nil {
		p.Services = []Service{}
	}
	if p.Errors == nil {
		p.Errors = []string{}
	}
	if p.Warnings == nil {
		p.Warnings = []string{}
	}
	for i := range p.Services {
		s := &p.Services[i]
		s.EnvKeys = sortedUnique(s.EnvKeys)
		s.Domains = sortedUnique(s.Domains)
		s.CapAdd = sortedUnique(s.CapAdd)
		s.Volumes = uniqueStrings(s.Volumes)
		if s.SourceType == "" {
			if s.Image != "" && !s.Build {
				s.SourceType = "image"
			} else {
				s.SourceType = "git"
			}
		}
	}
}

// ValidateApply checks the hard preconditions for translating a normalized
// plan into Drydock projects. It is pure and does not mutate plan or state.
func ValidateApply(p *Plan) error {
	if p == nil {
		return errors.New("importplan: plan is required")
	}
	var problems []string
	if len(p.Errors) > 0 {
		problems = append(problems, fmt.Sprintf("plan has %d blocking error(s): %s",
			len(p.Errors), strings.Join(p.Errors, "; ")))
	}
	if len(p.Services) == 0 {
		problems = append(problems, "plan contains no services")
	}
	for i := range p.Services {
		s := &p.Services[i]
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = "unnamed"
		}
		if p.Source == SourceDokku && !s.dokkuMetadata {
			problems = append(problems, fmt.Sprintf("service %s: empty Dokku directory has no migration metadata", name))
		}
		image := strings.TrimSpace(s.Image)
		context := strings.TrimSpace(s.BuildContext)
		if image == "" {
			if p.Source == SourceDokku {
				if !s.Build {
					problems = append(problems, fmt.Sprintf("service %s: missing both image and build context", name))
				}
			} else if !s.Build || context == "" {
				problems = append(problems, fmt.Sprintf("service %s: missing both image and build context", name))
			}
		}
		for _, capability := range s.CapAdd {
			if _, ok := allowedCapAdd[capability]; !ok {
				problems = append(problems, fmt.Sprintf("service %s: unsupported cap_add %q", name, capability))
			}
		}
	}
	if len(problems) > 0 {
		return errors.Join(stringsToErrors(problems)...)
	}
	return nil
}

func stringsToErrors(items []string) []error {
	out := make([]error, 0, len(items))
	for _, item := range items {
		out = append(out, errors.New(item))
	}
	return out
}

func normalizeCapAdd(service string, raw any, plan *Plan) []string {
	var entries []string
	switch value := raw.(type) {
	case nil:
		return nil
	case string:
		entries = []string{value}
	case []any:
		for _, item := range value {
			entries = append(entries, stringValue(item))
		}
	case []string:
		entries = append(entries, value...)
	default:
		plan.addWarning("%s: unsupported cap_add shape will be ignored", service)
		return nil
	}
	var out []string
	for _, entry := range entries {
		capability := strings.ToUpper(strings.TrimSpace(entry))
		capability = strings.TrimPrefix(capability, "CAP_")
		if capability == "" {
			continue
		}
		if _, ok := allowedCapAdd[capability]; !ok {
			plan.addWarning("%s: unsupported cap_add %q will be dropped", service, entry)
			continue
		}
		out = append(out, capability)
	}
	return sortedUnique(out)
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, exists := seen[value]; exists {
			continue
		}
		seen[value] = struct{}{}
		out = append(out, value)
	}
	return out
}

func sortedUnique(values []string) []string {
	out := uniqueStrings(values)
	sort.Strings(out)
	return out
}

func stringValue(raw any) string {
	switch value := raw.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(value)
	case fmt.Stringer:
		return strings.TrimSpace(value.String())
	default:
		return strings.TrimSpace(fmt.Sprint(value))
	}
}
