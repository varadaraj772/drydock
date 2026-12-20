package importplan

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

var envKeyPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ParseDokku parses a Dokku app directory, a Dokku root directory containing
// app subdirectories, or a single Dokku metadata file.
func ParseDokku(path string) (*Plan, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("dokku: stat %s: %w", path, err)
	}
	plan := newPlan(SourceDokku, path)
	if !info.IsDir() {
		base := filepath.Base(path)
		appName := filepath.Base(filepath.Dir(path))
		switch base {
		case "VHOST", "DOMAINS", "domains", "ENV", ".env", "env", "VOLUMES", "volumes":
		default:
			appName = strings.TrimSuffix(base, filepath.Ext(base))
		}
		if appName == "" || appName == "." || appName == "/" {
			appName = "app"
		}
		service := Service{Name: appName, SourceType: "git", Build: true}
		if found, err := parseDokkuFile(path, base, &service, plan, appName); err != nil {
			plan.addError("%s: %v", appName, err)
		} else {
			service.dokkuMetadata = found
		}
		plan.Services = append(plan.Services, service)
		plan.normalize()
		return plan, nil
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		return nil, fmt.Errorf("dokku: read %s: %w", path, err)
	}
	known := map[string]bool{"VHOST": true, "DOMAINS": true, "domains": true, "ENV": true, ".env": true, "env": true, "VOLUMES": true, "volumes": true}
	hasDirect := false
	var subdirs []string
	for _, entry := range entries {
		if known[entry.Name()] {
			hasDirect = true
		}
		if entry.IsDir() && !strings.HasPrefix(entry.Name(), ".") {
			subdirs = append(subdirs, entry.Name())
		}
	}
	if hasDirect || len(subdirs) == 0 {
		appName := filepath.Base(filepath.Clean(path))
		if appName == "" || appName == "." || appName == "/" {
			appName = "app"
		}
		service := Service{Name: appName, SourceType: "git", Build: true}
		service.dokkuMetadata = parseDokkuAppDir(path, &service, plan, appName)
		plan.Services = append(plan.Services, service)
	} else {
		sort.Strings(subdirs)
		for _, name := range subdirs {
			appPath := filepath.Join(path, name)
			service := Service{Name: name, SourceType: "git", Build: true}
			service.dokkuMetadata = parseDokkuAppDir(appPath, &service, plan, name)
			plan.Services = append(plan.Services, service)
		}
	}
	plan.normalize()
	return plan, nil
}

func parseDokkuAppDir(dir string, service *Service, plan *Plan, appName string) bool {
	files := []string{"VHOST", "DOMAINS", "domains", "ENV", ".env", "env", "VOLUMES", "volumes"}
	found := false
	for _, name := range files {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			plan.addError("%s: %v", appName, err)
			continue
		}
		if info.IsDir() {
			continue
		}
		fileFound, err := parseDokkuFile(path, name, service, plan, appName)
		if err != nil {
			plan.addError("%s: %v", appName, err)
			continue
		}
		if fileFound {
			found = true
		}
	}
	if service.Name == "" {
		service.Name = appName
	}
	return found
}

func parseDokkuFile(path, name string, service *Service, plan *Plan, appName string) (bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", name, err)
	}
	found := false
	lines := strings.Split(string(data), "\n")
	switch name {
	case "VHOST", "DOMAINS", "domains":
		for _, line := range lines {
			domains := splitDomains(line)
			if len(domains) > 0 {
				found = true
				service.Domains = append(service.Domains, domains...)
			}
		}
	case "VOLUMES", "volumes":
		for _, line := range lines {
			line = cleanLine(line)
			if line != "" {
				found = true
				service.Volumes = append(service.Volumes, line)
			}
		}
	case "ENV", ".env", "env":
		found = parseDokkuEnvLines(lines, service, plan, appName)
	default:
		// Generic Dokku metadata file: support KEY=VALUE hints for
		// domains, volumes and env keys.
		for lineNo, raw := range lines {
			line := cleanLine(raw)
			if line == "" {
				continue
			}
			found = true
			if strings.HasPrefix(strings.ToLower(line), "export ") {
				line = strings.TrimSpace(line[len("export "):])
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				service.Domains = append(service.Domains, splitDomains(line)...)
				continue
			}
			key = strings.TrimSpace(key)
			value = strings.TrimSpace(value)
			switch strings.ToUpper(key) {
			case "DOMAIN", "DOMAINS", "VHOST", "VHOSTS":
				service.Domains = append(service.Domains, splitDomains(value)...)
			case "VOLUME", "VOLUMES", "MOUNT", "MOUNTS":
				if value != "" {
					service.Volumes = append(service.Volumes, value)
				}
			default:
				if envKeyPattern.MatchString(key) {
					service.EnvKeys = append(service.EnvKeys, key)
				} else {
					plan.addWarning("%s: invalid env key on line %d will be skipped", appName, lineNo+1)
				}
			}
		}
	}
	return found, nil
}

func parseDokkuEnvLines(lines []string, service *Service, plan *Plan, appName string) bool {
	found := false
	for lineNo, raw := range lines {
		line := cleanLine(raw)
		if line == "" {
			continue
		}
		found = true
		if strings.HasPrefix(strings.ToLower(line), "export ") {
			line = strings.TrimSpace(line[len("export "):])
		}
		key, _, ok := strings.Cut(line, "=")
		if !ok {
			key = line
		}
		key = strings.TrimSpace(strings.Trim(key, `"'`))
		if key == "" {
			continue
		}
		if !envKeyPattern.MatchString(key) {
			plan.addWarning("%s: invalid env key on line %d will be skipped", appName, lineNo+1)
			continue
		}
		service.EnvKeys = append(service.EnvKeys, key)
	}
	return found
}

func cleanLine(line string) string {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return ""
	}
	if index := strings.Index(line, " #"); index >= 0 {
		line = strings.TrimSpace(line[:index])
	}
	return line
}

func splitDomains(raw string) []string {
	var out []string
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t' || r == '\r' || r == '\n'
	}) {
		domain := cleanDomain(part)
		if domain != "" {
			out = append(out, domain)
		}
	}
	return out
}

func cleanDomain(raw string) string {
	value := strings.TrimSpace(strings.Trim(raw, `"'`))
	if value == "" || strings.HasPrefix(value, "#") {
		return ""
	}
	if i := strings.Index(value, "://"); i >= 0 {
		value = value[i+3:]
	}
	if i := strings.IndexAny(value, "/?#"); i >= 0 {
		value = value[:i]
	}
	if i := strings.LastIndex(value, "@"); i >= 0 {
		value = value[i+1:]
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(value), "."))
	return value
}
