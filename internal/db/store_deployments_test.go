package db_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/db"
)

func TestDeploymentLifecycleStore(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	p, err := d.CreateProject(ctx, "Deploy", "deploy", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}

	previous := &db.Deployment{ProjectID: p.ID, Status: db.DeployActive, ImageRef: "old:1", ImageID: "sha256:old", ContainerID: "old", HostPort: 30001}
	if err := d.CreateDeployment(ctx, previous); err != nil {
		t.Fatal(err)
	}
	current := &db.Deployment{ProjectID: p.ID, ImageRef: "new:2", CommitSHA: "deadbeef"}
	if err := d.CreateDeployment(ctx, current); err != nil {
		t.Fatal(err)
	}
	if current.ID == "" || current.Status != db.DeployQueued {
		t.Fatalf("created = %+v", current)
	}

	active, err := d.ActiveDeployment(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if active.ID != previous.ID {
		t.Fatalf("active = %q", active.ID)
	}

	if err := d.SetDeploymentStatus(ctx, current.ID, db.DeployBuilding, "compiling"); err != nil {
		t.Fatal(err)
	}
	current.Status = db.DeployBuilding
	current.Error = "compiling"
	current.ContainerID = "candidate"
	current.HostPort = 41000
	current.ImageID = "sha256:new"
	current.PreviousDeploymentID = previous.ID
	if err := d.UpdateDeployment(ctx, current); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetDeployment(ctx, current.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ContainerID != "candidate" || got.HostPort != 41000 || got.PreviousDeploymentID != previous.ID {
		t.Fatalf("updated = %+v", got)
	}

	if err := d.SetDeploymentRuntime(ctx, current.ID, "new:2", "sha256:new2", "candidate2", 41001); err != nil {
		t.Fatal(err)
	}
	if err := d.SetDeploymentPrevious(ctx, current.ID, ""); err != nil {
		t.Fatal(err)
	}
	got, _ = d.GetDeployment(ctx, current.ID)
	if got.ContainerID != "candidate2" || got.HostPort != 41001 || got.PreviousDeploymentID != "" {
		t.Fatalf("runtime update = %+v", got)
	}

	list, err := d.ListDeployments(ctx, p.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("deployments = %d", len(list))
	}
}

func TestRouteStore(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	p, _ := d.CreateProject(ctx, "Route", "route", "", "main", "")

	if err := d.UpsertRoute(ctx, p.ID, "one.example.com", "drydock_route_"+p.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.SetRouteDeployment(ctx, p.ID, "dep_1"); err != nil {
		t.Fatal(err)
	}
	if err := d.UpsertRoute(ctx, p.ID, "two.example.com", "drydock_route_"+p.ID); err != nil {
		t.Fatal(err)
	}
	route, err := d.GetRoute(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if route.Host != "two.example.com" {
		t.Fatalf("host = %q", route.Host)
	}
	if route.CurrentDeploymentID != "dep_1" {
		t.Fatalf("upsert cleared current deployment: %q", route.CurrentDeploymentID)
	}
	if err := d.DeleteRoute(ctx, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetRoute(ctx, p.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("deleted route error = %v", err)
	}
}

func TestPinnedImagesKeepActiveAndRecent(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	p, _ := d.CreateProject(ctx, "Pinned", "pinned", "", "main", "")

	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ids := []string{"sha256:one", "sha256:two", "sha256:three", "sha256:four", "sha256:five"}
	for i, imageID := range ids {
		dep := &db.Deployment{
			ProjectID: p.ID,
			Status:    db.DeploySuperseded,
			ImageRef:  "app:v" + string(rune('1'+i)),
			ImageID:   imageID,
		}
		if err := d.CreateDeployment(ctx, dep); err != nil {
			t.Fatal(err)
		}
		ts := base.Add(time.Duration(i) * time.Minute).Format(time.RFC3339Nano)
		if _, err := d.Writer().ExecContext(ctx, `UPDATE deployments SET created_at = ? WHERE id = ?`, ts, dep.ID); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := d.SetDeploymentStatus(ctx, dep.ID, db.DeployActive, ""); err != nil {
				t.Fatal(err)
			}
		}
	}

	pinned, err := d.PinnedImageIDs(ctx, p.ID, 3)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"sha256:one": true, "sha256:three": true, "sha256:four": true, "sha256:five": true}
	if len(pinned) != len(want) {
		t.Fatalf("pinned = %v, want %v", pinned, want)
	}
	for _, id := range pinned {
		if !want[id] {
			t.Errorf("unexpected pinned image %q", id)
		}
	}
}

func TestImageStore(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	p, _ := d.CreateProject(ctx, "Images", "images", "", "main", "")

	if err := d.RecordImage(ctx, p.ID, "app:v1", "sha256:111"); err != nil {
		t.Fatal(err)
	}
	if err := d.RecordImage(ctx, p.ID, "app:v1", "sha256:222"); err != nil {
		t.Fatal(err)
	}
	images, err := d.ListProjectImages(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(images) != 1 || images[0].ImageID != "sha256:222" {
		t.Fatalf("images = %+v", images)
	}
	if images[0].LastUsedAt == nil {
		t.Fatal("last_used_at not set")
	}
	if err := d.DeleteImageRecord(ctx, images[0].ID); err != nil {
		t.Fatal(err)
	}
	images, _ = d.ListProjectImages(ctx, p.ID)
	if len(images) != 0 {
		t.Fatalf("images after delete = %+v", images)
	}
}

func TestRestoreProjectPreservesAndReconciles(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()

	restored, err := d.RestoreProject(ctx, db.Project{
		ID: "prj_restored", Name: "Restored", Slug: "restored",
		RepoURL: "https://example.com/r.git", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if restored.ID != "prj_restored" {
		t.Fatalf("id = %q", restored.ID)
	}
	if _, err := d.GetBuildConfig(ctx, restored.ID); err != nil {
		t.Fatalf("build config missing: %v", err)
	}

	second, err := d.RestoreProject(ctx, db.Project{
		ID: "prj_other", Name: "Restored Renamed", Slug: "restored",
		RepoURL: "https://example.com/new.git", Branch: "develop",
	})
	if err != nil {
		t.Fatal(err)
	}
	if second.ID != "prj_restored" {
		t.Fatalf("existing slug changed id: %q", second.ID)
	}
	if second.Name != "Restored Renamed" || second.Branch != "develop" {
		t.Fatalf("not reconciled: %+v", second)
	}
}

func TestMutationHookFires(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	var calls atomic.Int64
	d.OnMutate(func(context.Context) { calls.Add(1) })

	p, err := d.CreateProject(ctx, "Hooked", "hooked", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() == 0 {
		t.Fatal("hook did not fire on project create")
	}
	before := calls.Load()
	cfg, _ := d.GetBuildConfig(ctx, p.ID)
	cfg.InstallCmd = "npm ci"
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	if calls.Load() <= before {
		t.Fatal("hook did not fire on build config update")
	}
	before = calls.Load()
	if err := d.UpsertRoute(ctx, p.ID, "hooked.example.com", "drydock_route_"+p.ID); err != nil {
		t.Fatal(err)
	}
	if calls.Load() <= before {
		t.Fatal("hook did not fire on route update")
	}
	before = calls.Load()
	if err := d.PutEnvVar(ctx, p.ID, "KEY", []byte("cipher"), false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() <= before {
		t.Fatal("hook did not fire on env update")
	}
}
