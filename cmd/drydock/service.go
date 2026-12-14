package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/config"
	"github.com/varadaraj772/drydock/internal/docker"
	"github.com/varadaraj772/drydock/internal/secrets"
)

const serviceUsage = `Usage:
  drydock service list
  drydock service create --name NAME --engine postgres|redis|mongodb [flags]
  drydock service get NAME|ID
  drydock service update NAME|ID [flags]
  drydock service start|stop|restart|status NAME|ID
  drydock service delete NAME|ID [--delete-volume|--force]
  drydock service link PROJECT SERVICE
  drydock service unlink PROJECT SERVICE
  drydock service backup NAME|ID --out PATH
  drydock service restore NAME|ID --in PATH

Create flags:
  --image IMAGE          Engine image (defaults are pinned per engine)
  --username USER        Initial database user
  --password PASS        Initial password; generated when omitted
  --database NAME        Initial database name
  --memory-mb N          Container memory cap in MB
  --cpus N               CPU core cap
  --pids N               PID cap
  --expose-port          Publish the service port on 127.0.0.1

Update flags:
  --image IMAGE
  --username USER
  --password PASS
  --database NAME
  --memory-mb N
  --cpus N
  --pids N
  --expose-port
`

func serviceCmd(cfg config.Config, args []string) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Print(serviceUsage)
		return nil
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "list":
		return serviceList(cfg)
	case "create":
		return serviceCreate(cfg, rest)
	case "get", "status", "start", "stop", "restart", "delete", "backup", "restore":
		return serviceAction(cfg, sub, rest)
	case "update":
		return serviceUpdate(cfg, rest)
	case "link", "unlink":
		return serviceLinkCmd(cfg, sub, rest)
	default:
		return fmt.Errorf("unknown service command %q", sub)
	}
}

func openServiceManager(cfg config.Config) (*addons.Manager, func(), error) {
	database, err := openDatabase(cfg)
	if err != nil {
		return nil, nil, err
	}
	cipher, err := loadCipher(cfg.MasterKeyPath)
	if err != nil {
		database.Close()
		return nil, nil, err
	}
	secretManager := secrets.New(database, cipher)
	dockerClient, err := docker.New()
	if err != nil {
		database.Close()
		return nil, nil, err
	}
	manager := addons.New(database, dockerClient, secretManager, nil)
	cleanup := func() {
		_ = dockerClient.Close()
		_ = database.Close()
	}
	return manager, cleanup, nil
}

func serviceList(cfg config.Config) error {
	manager, cleanup, err := openServiceManager(cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx := context.Background()
	services, err := manager.List(ctx)
	if err != nil {
		return err
	}
	if len(services) == 0 {
		fmt.Println("no database services")
		return nil
	}
	fmt.Printf("%-18s %-10s %-26s %-8s %s\n", "NAME", "ENGINE", "HOST:PORT", "STATE", "PORTS")
	for i := range services {
		service := &services[i]
		status := manager.Status(ctx, service)
		ports := ""
		if status.HostPort > 0 {
			ports = fmt.Sprintf("127.0.0.1:%d", status.HostPort)
		}
		fmt.Printf("%-18s %-10s %-26s %-8s %s\n",
			service.Name, service.Engine,
			fmt.Sprintf("%s:%d", addons.Hostname(service.Name), addons.DefaultPort(service.Engine)),
			status.State, ports)
	}
	return nil
}

func serviceCreate(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock service create", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	name := fs.String("name", "", "service name")
	engine := fs.String("engine", "", "postgres, redis or mongodb")
	image := fs.String("image", "", "container image override")
	username := fs.String("username", "", "initial database user")
	password := fs.String("password", "", "initial password; generated when empty")
	database := fs.String("database", "", "initial database name")
	memory := fs.Int64("memory-mb", 0, "container memory cap in MB")
	cpus := fs.Float64("cpus", 0, "CPU core cap")
	pids := fs.Int64("pids", 0, "PID cap")
	expose := fs.Bool("expose-port", false, "publish on 127.0.0.1")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *name == "" || *engine == "" {
		return errors.New("--name and --engine are required")
	}
	manager, cleanup, err := openServiceManager(cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	service, err := manager.Create(ctx, addons.CreateInput{
		Name: *name, Engine: *engine, Image: *image, Username: *username,
		Password: *password, DatabaseName: *database,
		MemoryLimitMB: *memory, CPUCores: *cpus, PidsLimit: *pids, ExposePort: *expose,
	})
	if err != nil {
		return err
	}
	fmt.Printf("created service %s (%s)\n", service.Name, service.ID)
	fmt.Printf("network host: %s:%d\n", addons.Hostname(service.Name), addons.DefaultPort(service.Engine))
	fmt.Println("credentials: stored encrypted; use app links or Docker exec to access them")
	fmt.Println("warning:", addons.InitializationWarning)
	return nil
}

func serviceUpdate(cfg config.Config, args []string) error {
	fs := flag.NewFlagSet("drydock service update", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	image := fs.String("image", "", "container image")
	username := fs.String("username", "", "database user")
	password := fs.String("password", "", "new password")
	database := fs.String("database", "", "database name")
	memory := fs.Int64("memory-mb", 0, "memory cap in MB")
	cpus := fs.Float64("cpus", 0, "CPU core cap")
	pids := fs.Int64("pids", 0, "PID cap")
	expose := fs.Bool("expose-port", false, "publish on 127.0.0.1")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return errors.New("usage: drydock service update NAME|ID [flags]")
	}
	manager, cleanup, err := openServiceManager(cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	service, err := manager.Get(ctx, positional[0])
	if err != nil {
		return err
	}
	var update addons.UpdateInput
	set := make(map[string]bool)
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	if set["image"] {
		update.Image = image
	}
	if set["username"] {
		update.Username = username
	}
	if set["password"] {
		update.Password = password
	}
	if set["database"] {
		update.DatabaseName = database
	}
	if set["memory-mb"] {
		update.MemoryLimitMB = memory
	}
	if set["cpus"] {
		update.CPUCores = cpus
	}
	if set["pids"] {
		update.PidsLimit = pids
	}
	if set["expose-port"] {
		update.ExposePort = expose
	}
	service, err = manager.Update(ctx, service, update)
	if err != nil {
		return err
	}
	fmt.Printf("updated service %s\n", service.Name)
	fmt.Println("warning:", addons.InitializationWarning)
	return nil
}

func parseServiceArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	var flagArgs, positional []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") && arg != "-" {
			flagArgs = append(flagArgs, arg)
			if strings.Contains(arg, "=") {
				continue
			}
			name := strings.TrimLeft(arg, "-")
			f := fs.Lookup(name)
			if f == nil {
				continue
			}
			if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); !ok || !bf.IsBoolFlag() {
				if i+1 < len(args) {
					i++
					flagArgs = append(flagArgs, args[i])
				}
			}
		} else {
			positional = append(positional, arg)
		}
	}
	if err := fs.Parse(flagArgs); err != nil {
		return nil, err
	}
	return positional, nil
}

func serviceAction(cfg config.Config, action string, args []string) error {
	fs := flag.NewFlagSet("drydock service "+action, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	out := fs.String("out", "", "backup destination")
	in := fs.String("in", "", "restore source")
	deleteVolume := fs.Bool("delete-volume", false, "remove the persistent volume")
	force := fs.Bool("force", false, "confirm persistent volume removal")
	positional, err := parseServiceArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(positional) != 1 {
		return fmt.Errorf("usage: drydock service %s NAME|ID", action)
	}
	manager, cleanup, err := openServiceManager(cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	service, err := manager.Get(ctx, positional[0])
	if err != nil {
		return err
	}
	switch action {
	case "get", "status":
		status := manager.Status(ctx, service)
		fmt.Printf("%s (%s)\n", service.Name, service.ID)
		fmt.Printf("engine: %s\nimage: %s\nhost: %s:%d\nstate: %s\n",
			service.Engine, service.Image, addons.Hostname(service.Name),
			addons.DefaultPort(service.Engine), status.State)
		if status.HostPort > 0 {
			fmt.Printf("published: 127.0.0.1:%d\n", status.HostPort)
		}
		if status.Error != "" {
			fmt.Println("error:", status.Error)
		}
	case "start":
		err = manager.Start(ctx, service)
	case "stop":
		err = manager.Stop(ctx, service)
	case "restart":
		err = manager.Restart(ctx, service)
	case "delete":
		err = manager.Delete(ctx, service, *deleteVolume || *force)
		if err == nil {
			fmt.Printf("deleted service %s\n", service.Name)
		}
	case "backup":
		if *out == "" {
			return errors.New("--out is required")
		}
		var size int64
		size, err = manager.Backup(ctx, service, *out)
		if err == nil {
			fmt.Printf("backup: %s (%d bytes)\n", *out, size)
		}
	case "restore":
		if *in == "" {
			return errors.New("--in is required")
		}
		err = manager.Restore(ctx, service, *in)
		if err == nil {
			fmt.Printf("restored %s from %s\n", service.Name, *in)
		}
	default:
		return fmt.Errorf("unknown service action %q", action)
	}
	return err
}

func serviceLinkCmd(cfg config.Config, action string, args []string) error {
	if len(args) != 2 {
		return fmt.Errorf("usage: drydock service %s PROJECT SERVICE", action)
	}
	manager, cleanup, err := openServiceManager(cfg)
	if err != nil {
		return err
	}
	defer cleanup()
	ctx := context.Background()
	project, err := manager.DB.GetProject(ctx, args[0])
	if err != nil {
		project, err = manager.DB.GetProjectBySlug(ctx, args[0])
		if err != nil {
			return err
		}
	}
	service, err := manager.Get(ctx, args[1])
	if err != nil {
		return err
	}
	if action == "link" {
		if err := manager.Link(ctx, project.ID, service.ID); err != nil {
			return err
		}
		fmt.Printf("linked %s to %s\n", service.Name, project.Slug)
		fmt.Println("warning:", addons.LinkWarning)
		return nil
	}
	if err := manager.Unlink(ctx, project.ID, service.ID); err != nil {
		return err
	}
	fmt.Printf("unlinked %s from %s\n", service.Name, project.Slug)
	return nil
}
