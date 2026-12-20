// Package templates bundles curated one-click application templates and
// orchestrates creating projects, encrypted environment variables, optional
// database add-ons and the standard image deployment pipeline.
package templates

import (
	"crypto/rand"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

//go:embed presets/*.json
var presetFiles embed.FS

var presetOrder = []string{
	"presets/uptime-kuma.json",
	"presets/pocketbase.json",
	"presets/umami.json",
	"presets/vaultwarden.json",
	"presets/n8n.json",
}

// Template is the strict schema for one embedded app preset.
type Template struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Description    string            `json:"description"`
	Category       string            `json:"category"`
	Image          string            `json:"image"`
	Port           int               `json:"port"`
	HealthPath     string            `json:"health_path"`
	MemoryLimitMB  int64             `json:"memory_limit_mb"`
	CPUCores       float64           `json:"cpu_cores"`
	PidsLimit      int64             `json:"pids_limit"`
	CapAdd         []string          `json:"cap_add,omitempty"`
	Volumes        []string          `json:"volumes"`
	EnvDefaults    map[string]string `json:"env_defaults"`
	RequiredAddons []string          `json:"required_addons"`
}

var (
	// ErrNotFound reports an unknown template ID.
	ErrNotFound = errors.New("templates: template not found")
	// ErrInvalid reports invalid template data or deploy input.
	ErrInvalid = errors.New("templates: invalid")
	// ErrConflict reports an existing project name or slug.
	ErrConflict = errors.New("templates: project already exists")
	// ErrUnavailable reports missing server dependencies for a deploy.
	ErrUnavailable = errors.New("templates: dependency unavailable")
)

// All loads and validates the embedded templates in curated order.
func All() ([]Template, error) {
	list := make([]Template, 0, len(presetOrder))
	for _, name := range presetOrder {
		data, err := presetFiles.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("templates: read embedded %s: %w", name, err)
		}
		var template Template
		decoder := json.NewDecoder(strings.NewReader(string(data)))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&template); err != nil {
			return nil, fmt.Errorf("templates: decode %s: %w", name, err)
		}
		var trailing any
		if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("templates: trailing data in %s", name)
		}
		list = append(list, template)
	}
	if err := ValidateRegistry(list); err != nil {
		return nil, err
	}
	return list, nil
}

// Get returns one embedded template by ID.
func Get(id string) (*Template, error) {
	value := strings.TrimSpace(id)
	list, err := All()
	if err != nil {
		return nil, err
	}
	for i := range list {
		if list[i].ID == value {
			copy := cloneTemplate(list[i])
			return &copy, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", ErrNotFound, value)
}

// ValidateRegistry checks a set of templates for duplicate IDs and schema
// validity. It is used for the embedded presets and unit tests.
func ValidateRegistry(list []Template) error {
	if len(list) == 0 {
		return fmt.Errorf("%w: template registry is empty", ErrInvalid)
	}
	seen := make(map[string]struct{}, len(list))
	for i := range list {
		template := list[i]
		if err := Validate(template); err != nil {
			return fmt.Errorf("templates: %s: %w", template.ID, err)
		}
		if _, exists := seen[template.ID]; exists {
			return fmt.Errorf("%w: duplicate template id %q", ErrInvalid, template.ID)
		}
		seen[template.ID] = struct{}{}
	}
	return nil
}

// Validate enforces the embedded template schema.
func Validate(template Template) error {
	id := strings.TrimSpace(template.ID)
	if id == "" || !validID(id) {
		return fmt.Errorf("%w: id must use lowercase letters, digits and hyphens", ErrInvalid)
	}
	if strings.TrimSpace(template.Name) == "" {
		return fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if strings.TrimSpace(template.Description) == "" {
		return fmt.Errorf("%w: description is required", ErrInvalid)
	}
	if strings.TrimSpace(template.Category) == "" {
		return fmt.Errorf("%w: category is required", ErrInvalid)
	}
	image := strings.TrimSpace(template.Image)
	if image == "" || strings.ContainsAny(image, " \t\r\n") {
		return fmt.Errorf("%w: image is required", ErrInvalid)
	}
	if template.Port < 1 || template.Port > 65535 {
		return fmt.Errorf("%w: port %d must be between 1 and 65535", ErrInvalid, template.Port)
	}
	health := strings.TrimSpace(template.HealthPath)
	if health == "" || !strings.HasPrefix(health, "/") || strings.ContainsAny(health, " \t\r\n") {
		return fmt.Errorf("%w: health_path must be an absolute path", ErrInvalid)
	}
	if template.MemoryLimitMB <= 0 {
		return fmt.Errorf("%w: memory_limit_mb must be positive", ErrInvalid)
	}
	if template.CPUCores <= 0 {
		return fmt.Errorf("%w: cpu_cores must be positive", ErrInvalid)
	}
	if template.PidsLimit <= 0 {
		return fmt.Errorf("%w: pids_limit must be positive", ErrInvalid)
	}
	seenCaps := make(map[string]struct{}, len(template.CapAdd))
	for _, capability := range template.CapAdd {
		if err := docker.ValidateCapAdd(capability); err != nil {
			return fmt.Errorf("%w: cap_add: %v", ErrInvalid, err)
		}
		if _, exists := seenCaps[capability]; exists {
			return fmt.Errorf("%w: duplicate cap_add %q", ErrInvalid, capability)
		}
		seenCaps[capability] = struct{}{}
	}
	seenVolumes := make(map[string]struct{}, len(template.Volumes))
	for _, volume := range template.Volumes {
		if !docker.ValidateVolumePath(volume) {
			return fmt.Errorf("%w: volume %q must be an absolute clean container path", ErrInvalid, volume)
		}
		if _, exists := seenVolumes[volume]; exists {
			return fmt.Errorf("%w: duplicate volume %q", ErrInvalid, volume)
		}
		seenVolumes[volume] = struct{}{}
	}
	if template.EnvDefaults == nil {
		return fmt.Errorf("%w: env_defaults is required", ErrInvalid)
	}
	for key, value := range template.EnvDefaults {
		if err := secrets.ValidateEnvKey(key); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalid, err)
		}
		if strings.Contains(value, "\x00") {
			return fmt.Errorf("%w: env %s contains a NUL byte", ErrInvalid, key)
		}
		if strings.Contains(value, "{{") || strings.Contains(value, "}}") {
			if _, _, ok := parseSecretPlaceholder(value); !ok {
				return fmt.Errorf("%w: env %s has an invalid secret placeholder", ErrInvalid, key)
			}
		}
	}
	seenAddons := make(map[string]struct{}, len(template.RequiredAddons))
	for _, engine := range template.RequiredAddons {
		if err := addons.ValidateEngine(engine); err != nil {
			return fmt.Errorf("%w: required_addons: %v", ErrInvalid, engine)
		}
		if _, exists := seenAddons[engine]; exists {
			return fmt.Errorf("%w: duplicate required add-on %q", ErrInvalid, engine)
		}
		seenAddons[engine] = struct{}{}
	}
	return nil
}

func validID(value string) bool {
	if len(value) < 2 || len(value) > 64 {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		if c == '-' && i > 0 && i < len(value)-1 {
			continue
		}
		return false
	}
	return true
}

// IsSecretPlaceholder reports whether an environment default is a
// {{secret:N}} placeholder that produces a generated secret at deploy time.
func IsSecretPlaceholder(value string) bool {
	_, _, ok := parseSecretPlaceholder(value)
	return ok
}

func parseSecretPlaceholder(value string) (int, string, bool) {
	if !strings.HasPrefix(value, "{{secret:") || !strings.HasSuffix(value, "}}") {
		return 0, "", false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(value, "{{secret:"), "}}")
	bytes, err := strconv.Atoi(inner)
	if err != nil || bytes < 8 || bytes > 64 {
		return 0, "", false
	}
	return bytes, inner, true
}

// GeneratedSecretKeys returns the sorted environment keys whose default is an
// auto-generated secret placeholder.
func GeneratedSecretKeys(template Template) []string {
	var keys []string
	for key, value := range template.EnvDefaults {
		if _, _, ok := parseSecretPlaceholder(value); ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

// EnvKeys returns sorted environment variable names for a template.
func EnvKeys(template Template) []string {
	keys := make([]string, 0, len(template.EnvDefaults))
	for key := range template.EnvDefaults {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// RenderEnv expands defaults and generates cryptographically random values for
// secret placeholders. When random is nil crypto/rand.Reader is used.
func RenderEnv(template Template, random io.Reader) (map[string]string, []string, error) {
	if random == nil {
		random = rand.Reader
	}
	out := make(map[string]string, len(template.EnvDefaults))
	var generated []string
	for _, key := range EnvKeys(template) {
		value := template.EnvDefaults[key]
		bytes, _, isSecret := parseSecretPlaceholder(value)
		if !isSecret {
			out[key] = value
			continue
		}
		buf := make([]byte, bytes)
		if _, err := io.ReadFull(random, buf); err != nil {
			return nil, nil, fmt.Errorf("%w: generate secret for %s: %v", ErrUnavailable, key, err)
		}
		out[key] = base64.RawURLEncoding.EncodeToString(buf)
		generated = append(generated, key)
	}
	sort.Strings(generated)
	return out, generated, nil
}

func cloneTemplate(template Template) Template {
	copy := template
	copy.CapAdd = append([]string{}, template.CapAdd...)
	copy.Volumes = append([]string{}, template.Volumes...)
	copy.RequiredAddons = append([]string{}, template.RequiredAddons...)
	copy.EnvDefaults = make(map[string]string, len(template.EnvDefaults))
	for key, value := range template.EnvDefaults {
		copy.EnvDefaults[key] = value
	}
	return copy
}
