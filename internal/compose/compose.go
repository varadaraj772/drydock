// Package compose parses Docker Compose files into a Drydock preview and can
// apply the plan as projects, environment variables and optional database
// services. Parsing is side-effect free; apply is explicit.
package compose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

// Port is a parsed compose port mapping.
type Port struct {
	Host      int    `json:"host,omitempty"`
	Container int    `json:"container"`
	Protocol  string `json:"protocol,omitempty"`
	Raw       string `json:"raw,omitempty"`
}

// App is one application service in the preview.
type App struct {
	Name          string   `json:"name"`
	Kind          string   `json:"kind"`
	SourceType    string   `json:"source_type"`
	Image         string   `json:"image,omitempty"`
	Build         bool     `json:"build"`
	BuildContext  string   `json:"build_context,omitempty"`
	Dockerfile    string   `json:"dockerfile,omitempty"`
	Ports         []Port   `json:"ports,omitempty"`
	ContainerPort int      `json:"container_port"`
	Environment   []string `json:"environment,omitempty"`
	Volumes       []string `json:"volumes,omitempty"`
	MemoryMB      int64    `json:"memory_mb,omitempty"`
	CPUs          float64  `json:"cpus,omitempty"`
}

// Addon is one database service in the preview.
type Addon struct {
	Name        string   `json:"name"`
	Kind        string   `json:"kind"`
	Engine      string   `json:"engine"`
	Image       string   `json:"image"`
	Ports       []Port   `json:"ports,omitempty"`
	Environment []string `json:"environment,omitempty"`
	Volumes     []string `json:"volumes,omitempty"`
	MemoryMB    int64    `json:"memory_mb,omitempty"`
	CPUs        float64  `json:"cpus,omitempty"`
}

// Preview is safe to return from the API: environment variable values are
// replaced by key names only.
type Preview struct {
	Services []App    `json:"services"`
	Addons   []Addon  `json:"addons"`
	Warnings []string `json:"warnings,omitempty"`
}

type appPlan struct {
	preview App
	env     map[string]string
}

type addonPlan struct {
	preview Addon
	env     map[string]string
}

// Plan is a parsed compose file. The preview is safe to serialise; the raw
// environment values are kept only for apply.
type Plan struct {
	Preview Preview
	apps    []appPlan
	addons  []addonPlan
}

var addonImages = []struct {
	match  string
	engine string
}{
	{"postgres", db.ServicePostgres},
	{"postgis", db.ServicePostgres},
	{"valkey", db.ServiceRedis},
	{"redis", db.ServiceRedis},
	{"mongodb", db.ServiceMongoDB},
	{"mongo", db.ServiceMongoDB},
}

// Parse parses a compose document. It never contacts Docker or the database.
func Parse(data []byte) (*Plan, error) {
	var root map[string]any
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("compose: parse yaml: %w", err)
	}
	if root == nil {
		return nil, errors.New("compose: document is empty")
	}
	rawServices, ok := asMap(root["services"])
	if !ok || len(rawServices) == 0 {
		return nil, errors.New("compose: services are required")
	}
	plan := &Plan{Preview: Preview{Services: []App{}, Addons: []Addon{}}}
	for _, name := range sortedKeys(rawServices) {
		raw, ok := asMap(rawServices[name])
		if !ok {
			plan.Preview.Warnings = append(plan.Preview.Warnings, fmt.Sprintf("%s: service definition is not a mapping", name))
			continue
		}
		image := stringValue(raw["image"])
		build, buildContext, dockerfile := parseBuild(raw["build"])
		engine := classify(image)
		if engine != "" {
			addon := addonPlan{
				preview: Addon{
					Name: name, Kind: "addon", Engine: engine, Image: image,
					Ports: parsePorts(raw["ports"]), Environment: envKeys(raw["environment"]),
					Volumes: parseVolumes(raw["volumes"]),
				},
				env: envValues(raw["environment"]),
			}
			applyLimits(&addon.preview.MemoryMB, &addon.preview.CPUs, raw)
			if addon.preview.Image == "" {
				addon.preview.Image = addons.DefaultImage(engine)
			}
			plan.addons = append(plan.addons, addon)
			plan.Preview.Addons = append(plan.Preview.Addons, addon.preview)
			continue
		}
		if image == "" && !build {
			plan.Preview.Warnings = append(plan.Preview.Warnings, fmt.Sprintf("%s: service has neither image nor build", name))
			continue
		}
		app := appPlan{
			preview: App{
				Name: name, Kind: "app", Image: image, Build: build,
				BuildContext: buildContext, Dockerfile: dockerfile,
				Ports: parsePorts(raw["ports"]), Environment: envKeys(raw["environment"]),
				Volumes: parseVolumes(raw["volumes"]),
			},
			env: envValues(raw["environment"]),
		}
		if image != "" && !build {
			app.preview.SourceType = db.SourceImage
		} else {
			app.preview.SourceType = db.SourceGit
		}
		app.preview.ContainerPort = firstContainerPort(app.preview.Ports)
		if app.preview.ContainerPort == 0 {
			app.preview.ContainerPort = 3000
		}
		applyLimits(&app.preview.MemoryMB, &app.preview.CPUs, raw)
		if build && image == "" {
			plan.Preview.Warnings = append(plan.Preview.Warnings,
				fmt.Sprintf("%s: local build context is recorded, but connect a Git repository before deploying", name))
		}
		plan.apps = append(plan.apps, app)
		plan.Preview.Services = append(plan.Preview.Services, app.preview)
	}
	if len(plan.Preview.Services) == 0 && len(plan.Preview.Addons) == 0 {
		return nil, errors.New("compose: no importable services were found")
	}
	return plan, nil
}

// ApplyResult reports what an import created or updated.
type ApplyResult struct {
	Projects []string `json:"projects"`
	Services []string `json:"services"`
	EnvVars  int      `json:"env_vars"`
	Warnings []string `json:"warnings,omitempty"`
}

// Importer applies a plan to the database and Docker.
type Importer struct {
	DB       *db.DB
	Secrets  *secrets.Manager
	Services *addons.Manager
	Logger   *slog.Logger
}

// Apply creates projects, encrypted environment variables and database
// services. Existing project slugs and service names are reused.
func (i *Importer) Apply(ctx context.Context, plan *Plan, domainSuffix string) (ApplyResult, error) {
	if plan == nil {
		return ApplyResult{}, errors.New("compose: plan is required")
	}
	if i.DB == nil || i.Secrets == nil {
		return ApplyResult{}, errors.New("compose: database and secrets are required")
	}
	result := ApplyResult{Warnings: append([]string(nil), plan.Preview.Warnings...)}
	var failures []error
	suffix := strings.Trim(strings.TrimSpace(domainSuffix), ".")
	for _, app := range plan.apps {
		project, err := i.applyApp(ctx, app, suffix)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", app.preview.Name, err))
			continue
		}
		result.Projects = append(result.Projects, project.Slug)
		for key, value := range app.env {
			if err := secrets.ValidateEnvKey(key); err != nil {
				result.Warnings = append(result.Warnings, fmt.Sprintf("%s: skipped env %s: %v", app.preview.Name, key, err))
				continue
			}
			if err := i.Secrets.SetEnv(ctx, project.ID, key, value, false); err != nil {
				failures = append(failures, fmt.Errorf("%s env %s: %w", app.preview.Name, key, err))
				continue
			}
			result.EnvVars++
		}
	}
	for _, addon := range plan.addons {
		if i.Services == nil {
			result.Warnings = append(result.Warnings, fmt.Sprintf("%s: database services are not configured", addon.preview.Name))
			continue
		}
		service, err := i.applyAddon(ctx, addon)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", addon.preview.Name, err))
			continue
		}
		result.Services = append(result.Services, service.Name)
	}
	return result, errors.Join(failures...)
}

func (i *Importer) applyApp(ctx context.Context, app appPlan, suffix string) (*db.Project, error) {
	slug := slugify(app.preview.Name)
	if slug == "" {
		return nil, errors.New("compose: app name does not produce a valid slug")
	}
	project, err := i.DB.GetProjectBySlug(ctx, slug)
	if errors.Is(err, db.ErrNotFound) {
		project, err = i.DB.CreateProject(ctx, app.preview.Name, slug, "", "main", "")
	}
	if err != nil {
		return nil, err
	}
	project.SourceType = app.preview.SourceType
	project.ImageRef = app.preview.Image
	if err := i.DB.UpdateProject(ctx, project); err != nil {
		return nil, err
	}
	buildMode := db.BuildModeLocal
	if app.preview.SourceType == db.SourceImage {
		buildMode = db.BuildModeRemote
	}
	config := db.BuildConfig{
		ProjectID: project.ID, BuildMode: buildMode,
		DockerfilePath: app.preview.Dockerfile, ContainerPort: app.preview.ContainerPort,
		HealthPath: "/", MemoryBytes: app.preview.MemoryMB << 20,
		NanoCPUs: int64(math.Round(app.preview.CPUs * 1_000_000_000)),
	}
	if config.DockerfilePath == "" {
		config.DockerfilePath = "Dockerfile"
	}
	if err := i.DB.SaveBuildConfig(ctx, config); err != nil {
		return nil, err
	}
	if suffix != "" {
		host := slug + "." + suffix
		if err := i.DB.UpsertRoute(ctx, project.ID, host, "drydock_route_"+project.ID); err != nil {
			return nil, err
		}
	}
	return project, nil
}

func (i *Importer) applyAddon(ctx context.Context, addon addonPlan) (*db.Service, error) {
	name := strings.ToLower(slugify(addon.preview.Name))
	if name == "" {
		return nil, errors.New("compose: add-on name does not produce a valid slug")
	}
	if existing, err := i.Services.Get(ctx, name); err == nil {
		return existing, nil
	} else if !errors.Is(err, db.ErrNotFound) {
		return nil, err
	}
	input := addons.CreateInput{
		Name: name, Engine: addon.preview.Engine, Image: addon.preview.Image,
		MemoryLimitMB: addon.preview.MemoryMB, CPUCores: addon.preview.CPUs,
	}
	switch addon.preview.Engine {
	case db.ServicePostgres:
		input.Username = addon.env["POSTGRES_USER"]
		input.Password = addon.env["POSTGRES_PASSWORD"]
		input.DatabaseName = addon.env["POSTGRES_DB"]
	case db.ServiceMongoDB:
		input.Username = addon.env["MONGO_INITDB_ROOT_USERNAME"]
		input.Password = addon.env["MONGO_INITDB_ROOT_PASSWORD"]
		input.DatabaseName = addon.env["MONGO_INITDB_DATABASE"]
	case db.ServiceRedis:
		input.Password = addon.env["REDIS_PASSWORD"]
	}
	service, err := i.Services.Create(ctx, input)
	if err != nil {
		return nil, err
	}
	return service, nil
}

func classify(image string) string {
	base := strings.ToLower(image)
	if base == "" {
		return ""
	}
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	if i := strings.IndexAny(base, ":@"); i >= 0 {
		base = base[:i]
	}
	for _, candidate := range addonImages {
		if strings.Contains(base, candidate.match) {
			return candidate.engine
		}
	}
	return ""
}

func parseBuild(raw any) (bool, string, string) {
	switch value := raw.(type) {
	case string:
		if strings.TrimSpace(value) == "" {
			return false, "", ""
		}
		return true, value, "Dockerfile"
	case map[string]any:
		context := stringValue(value["context"])
		dockerfile := stringValue(value["dockerfile"])
		if dockerfile == "" {
			dockerfile = "Dockerfile"
		}
		return true, context, dockerfile
	default:
		return false, "", ""
	}
}

func parsePorts(raw any) []Port {
	items, ok := asSlice(raw)
	if !ok {
		return nil
	}
	var out []Port
	for _, item := range items {
		if port, ok := parsePort(item); ok {
			out = append(out, port)
		}
	}
	return out
}

func parsePort(raw any) (Port, bool) {
	switch value := raw.(type) {
	case string:
		return parsePortString(value)
	case map[string]any:
		port := Port{
			Host:      intValue(value["published"]),
			Container: intValue(value["target"]),
			Protocol:  stringValue(value["protocol"]),
			Raw:       fmt.Sprint(value),
		}
		if port.Protocol == "" {
			port.Protocol = "tcp"
		}
		return port, port.Container > 0
	default:
		return Port{}, false
	}
}

func parsePortString(raw string) (Port, bool) {
	value := strings.TrimSpace(raw)
	port := Port{Raw: value, Protocol: "tcp"}
	if i := strings.IndexByte(value, '/'); i >= 0 {
		port.Protocol = strings.ToLower(value[i+1:])
		value = value[:i]
	}
	parts := strings.Split(value, ":")
	switch len(parts) {
	case 1:
		port.Container, _ = strconv.Atoi(parts[0])
	case 2:
		port.Host, _ = strconv.Atoi(parts[0])
		port.Container, _ = strconv.Atoi(parts[1])
	case 3:
		port.Host, _ = strconv.Atoi(parts[1])
		port.Container, _ = strconv.Atoi(parts[2])
	default:
		return Port{}, false
	}
	return port, port.Container > 0
}

func firstContainerPort(ports []Port) int {
	for _, port := range ports {
		if port.Container > 0 && (port.Protocol == "" || port.Protocol == "tcp") {
			return port.Container
		}
	}
	return 0
}

func parseVolumes(raw any) []string {
	items, ok := asSlice(raw)
	if !ok {
		return nil
	}
	var out []string
	for _, item := range items {
		switch value := item.(type) {
		case string:
			out = append(out, value)
		case map[string]any:
			source := stringValue(value["source"])
			target := stringValue(value["target"])
			if target != "" {
				out = append(out, source+":"+target)
			}
		}
	}
	return out
}

func envKeys(raw any) []string {
	values := envValues(raw)
	if len(values) == 0 {
		return nil
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sortStrings(keys)
	return keys
}

func envValues(raw any) map[string]string {
	out := make(map[string]string)
	switch value := raw.(type) {
	case map[string]any:
		for key, item := range value {
			if item == nil {
				out[key] = ""
				continue
			}
			out[key] = fmt.Sprint(item)
		}
	case []any:
		for _, item := range value {
			pair := fmt.Sprint(item)
			key, val, _ := strings.Cut(pair, "=")
			key = strings.TrimSpace(key)
			if key != "" {
				out[key] = val
			}
		}
	}
	return out
}

func applyLimits(memoryMB *int64, cpus *float64, raw map[string]any) {
	if deploy, ok := asMap(raw["deploy"]); ok {
		if resources, ok := asMap(deploy["resources"]); ok {
			if limits, ok := asMap(resources["limits"]); ok {
				*memoryMB = parseMemory(limits["memory"]) >> 20
				*cpus = parseCPUs(limits["cpus"])
			}
		}
	}
	if *memoryMB == 0 {
		*memoryMB = parseMemory(raw["mem_limit"]) >> 20
	}
	if *cpus == 0 {
		*cpus = parseCPUs(raw["cpus"])
	}
}

func parseMemory(raw any) int64 {
	switch value := raw.(type) {
	case float64:
		return int64(value)
	case int:
		return int64(value)
	case int64:
		return value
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
		return int64(number * multiplier)
	default:
		return 0
	}
}

func parseCPUs(raw any) float64 {
	switch value := raw.(type) {
	case float64:
		return value
	case int:
		return float64(value)
	case string:
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			return 0
		}
		return number
	default:
		return 0
	}
}

func asMap(raw any) (map[string]any, bool) {
	value, ok := raw.(map[string]any)
	return value, ok
}

func asSlice(raw any) ([]any, bool) {
	value, ok := raw.([]any)
	return value, ok
}

func stringValue(raw any) string {
	if raw == nil {
		return ""
	}
	if value, ok := raw.(string); ok {
		return strings.TrimSpace(value)
	}
	return strings.TrimSpace(fmt.Sprint(raw))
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
		number, _ := strconv.Atoi(value)
		return number
	default:
		return 0
	}
}

func sortedKeys(values map[string]any) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sortStrings(keys)
	return keys
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

var slugPattern = regexp.MustCompile(`[^a-z0-9]+`)

func slugify(value string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	value = slugPattern.ReplaceAllString(value, "-")
	return strings.Trim(value, "-")
}
