package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/caddy"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/deploy"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/notify"
	"github.com/varadaraj772/drydock/internal/pipeline"
	"github.com/varadaraj772/drydock/internal/registry"
	"github.com/varadaraj772/drydock/internal/secrets"
	"github.com/varadaraj772/drydock/internal/templates"
)

const templateUsage = `Template commands:
  drydock template list [--json]
  drydock template show <id> [--json]
  drydock template deploy <id> --name <project> [--domain <domain>] [--dry-run]
`

func templateCmd(cfg config.Config, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(templateUsage)
		return nil
	}
	switch args[0] {
	case "list":
		return templateListCmd(args[1:])
	case "show":
		return templateShowCmd(args[1:])
	case "deploy":
		return templateDeployCmd(cfg, args[1:])
	default:
		return fmt.Errorf("unknown template command %q", args[0])
	}
}

func templateListCmd(args []string) error {
	fs := flag.NewFlagSet("drydock template list", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit templates as JSON")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 0 {
		return errors.New("usage: drydock template list [--json]")
	}
	list, err := templates.All()
	if err != nil {
		return err
	}
	if *jsonOut {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(list)
	}
	fmt.Printf("%-14s %-14s %-18s %-6s %-8s %-12s %s\n",
		"ID", "CATEGORY", "NAME", "PORT", "MEMORY", "ADD-ONS", "IMAGE")
	for _, template := range list {
		addonsList := "none"
		if len(template.RequiredAddons) > 0 {
			addonsList = strings.Join(template.RequiredAddons, ",")
		}
		fmt.Printf("%-14s %-14s %-18s %-6d %-8d %-12s %s\n",
			template.ID, template.Category, template.Name, template.Port,
			template.MemoryLimitMB, addonsList, template.Image)
	}
	return nil
}

func templateShowCmd(args []string) error {
	fs := flag.NewFlagSet("drydock template show", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	jsonOut := fs.Bool("json", false, "emit template as JSON")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock template show <id>")
	}
	template, err := templates.Get(positional[0])
	if err != nil {
		return err
	}
	if *jsonOut {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		return encoder.Encode(template)
	}
	fmt.Printf("ID: %s\n", template.ID)
	fmt.Printf("Name: %s\n", template.Name)
	fmt.Printf("Category: %s\n", template.Category)
	fmt.Printf("Description: %s\n", template.Description)
	fmt.Printf("Image: %s\n", template.Image)
	fmt.Printf("Port: %d\n", template.Port)
	fmt.Printf("Health path: %s\n", template.HealthPath)
	fmt.Printf("Memory limit: %d MB\n", template.MemoryLimitMB)
	fmt.Printf("CPU cores: %g\n", template.CPUCores)
	fmt.Printf("PIDs limit: %d\n", template.PidsLimit)
	if len(template.Volumes) == 0 {
		fmt.Println("Volumes: none")
	} else {
		fmt.Printf("Volumes: %s\n", strings.Join(template.Volumes, ", "))
	}
	if len(template.CapAdd) == 0 {
		fmt.Println("Cap add: none")
	} else {
		fmt.Printf("Cap add: %s\n", strings.Join(template.CapAdd, ", "))
	}
	if len(template.RequiredAddons) == 0 {
		fmt.Println("Required add-ons: none")
	} else {
		fmt.Printf("Required add-ons: %s\n", strings.Join(template.RequiredAddons, ", "))
	}
	fmt.Println("Environment defaults:")
	for _, key := range templates.EnvKeys(*template) {
		value := template.EnvDefaults[key]
		if strings.HasPrefix(value, "{{secret:") {
			value = "generated secret"
		}
		fmt.Printf("  %s=%s\n", key, value)
	}
	return nil
}

func templateDeployCmd(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock template deploy", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "", "project name")
	domain := fs.String("domain", "", "optional public hostname")
	dryRun := fs.Bool("dry-run", false, "preview without creating anything")
	fs.StringVar(&cfg.DBPath, "db", cfg.DBPath, "SQLite database path")
	fs.StringVar(&cfg.MasterKeyPath, "master-key", cfg.MasterKeyPath, "AES master key path")
	fs.StringVar(&cfg.CaddySocket, "caddy-socket", cfg.CaddySocket, "Caddy admin Unix socket")
	fs.StringVar(&cfg.DataDir, "data-dir", cfg.DataDir, "data directory")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock template deploy <id> --name <project> [--domain <domain>] [--dry-run]")
	}
	if strings.TrimSpace(*name) == "" {
		return errors.New("--name is required")
	}
	id := positional[0]
	input := templates.DeployInput{Name: *name, Domain: *domain}
	if *dryRun {
		plan, err := templates.Preview(id, input)
		if err != nil {
			return err
		}
		fmt.Println("Dry run: no changes were made.")
		fmt.Printf("template: %s (%s)\n", plan.TemplateID, plan.TemplateName)
		fmt.Printf("project: %s (slug %s)\n", plan.Name, plan.Slug)
		fmt.Printf("domain: %s\n", plan.Domain)
		fmt.Printf("image: %s\n", plan.Image)
		fmt.Printf("port: %d\n", plan.Port)
		fmt.Printf("health_path: %s\n", plan.HealthPath)
		fmt.Printf("memory_limit_mb: %d\n", plan.MemoryLimitMB)
		fmt.Printf("cpu_cores: %g\n", plan.CPUCores)
		fmt.Printf("pids_limit: %d\n", plan.PidsLimit)
		if len(plan.Volumes) == 0 {
			fmt.Println("volumes: none")
		} else {
			fmt.Printf("volumes: %s\n", strings.Join(plan.Volumes, ", "))
		}
		if len(plan.CapAdd) == 0 {
			fmt.Println("cap_add: none")
		} else {
			fmt.Printf("cap_add: %s\n", strings.Join(plan.CapAdd, ", "))
		}
		if len(plan.RequiredAddons) == 0 {
			fmt.Println("required_addons: none")
		} else {
			fmt.Printf("required_addons: %s\n", strings.Join(plan.RequiredAddons, ", "))
		}
		fmt.Printf("env_keys: %s\n", strings.Join(plan.EnvKeys, ", "))
		if len(plan.GeneratedSecrets) > 0 {
			fmt.Printf("generated_secrets: %s\n", strings.Join(plan.GeneratedSecrets, ", "))
		}
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Minute)
	defer cancel()
	database, err := openDatabase(cfg)
	if err != nil {
		return err
	}
	defer database.Close()
	cipher, err := loadCipher(cfg.MasterKeyPath)
	if err != nil {
		return err
	}
	secretManager := secrets.New(database, cipher)
	if err := secretManager.Refresh(ctx); err != nil {
		return err
	}
	dockerClient, err := docker.New()
	if err != nil {
		return err
	}
	defer dockerClient.Close()
	caddyClient := caddy.New(cfg.CaddySocket)
	deployer := deploy.New(database, dockerClient, &deploy.CaddyProxy{Client: caddyClient}, deploy.Options{RootCtx: ctx})
	registryManager := registry.New(database, secretManager)
	serviceManager := addons.New(database, dockerClient, secretManager, slog.Default())
	notifier := notify.New(database, secretManager, nil, slog.Default())
	notifier.SetRootContext(ctx)
	pipe := pipeline.New(pipeline.Options{
		DB: database, Secrets: secretManager, Deployer: deployer,
		Registry: registryManager, Services: serviceManager, Notifier: notifier,
		DataDir: cfg.DataDir, RootCtx: ctx, Logger: slog.Default(),
		VolumeRemover: dockerClient, RouteDeleter: caddyClient,
	})
	service := templates.NewService(templates.Options{
		DB: database, Secrets: secretManager, Services: serviceManager,
		Deployer: pipe, Logger: slog.Default(),
	})
	result, err := service.Deploy(ctx, id, input)
	if err != nil {
		notifier.Close()
		caddyClient.CloseIdleConnections()
		return err
	}
	fmt.Printf("template %s queued project %s (slug %s, domain %s)\n",
		result.TemplateID, result.ProjectName, result.ProjectSlug, result.Domain)
	for _, addon := range result.Addons {
		action := "reused"
		if addon.Created {
			action = "created"
		}
		fmt.Printf("addon: %s %s (%s)\n", action, addon.Name, addon.Engine)
	}
	fmt.Printf("environment: %d encrypted variables (%d generated secrets)\n",
		len(result.EnvKeys), len(result.GeneratedSecrets))
	if result.DeploymentID != "" {
		fmt.Printf("deployment queued: %s\n", result.DeploymentID)
	}
	pipe.Wait()
	notifier.Close()
	caddyClient.CloseIdleConnections()
	if result.DeploymentID == "" {
		return nil
	}
	stored, err := database.GetDeployment(ctx, result.DeploymentID)
	if err != nil {
		if errors.Is(err, db.ErrNotFound) {
			return fmt.Errorf("template deploy %s failed before becoming active; project and created volumes were cleaned up", id)
		}
		return err
	}
	if stored.Status != db.DeployActive {
		if stored.Error != "" {
			return fmt.Errorf("template deploy %s: %s", stored.Status, stored.Error)
		}
		return fmt.Errorf("template deploy finished in state %s", stored.Status)
	}
	fmt.Printf("image active: %s\n", stored.ImageRef)
	return nil
}
