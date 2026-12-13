package state_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/varadaraj772/drydock/internal/state"
)

func TestMirrorTracksMutations(t *testing.T) {
	d := openDB(t, t.TempDir())
	path := filepath.Join(t.TempDir(), "drydock.toml")
	mirror := state.NewMirror(d, path)
	d.OnMutate(mirror.OnMutate)

	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Mirrored", "mirrored", "https://example.com/m.git", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("mirror not written on project create: %v", err)
	}
	snapshot, err := state.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Projects) != 1 || snapshot.Projects[0].Slug != "mirrored" {
		t.Fatalf("mirror = %+v", snapshot)
	}

	if err := d.UpsertRoute(ctx, project.ID, "mirrored.example.com", "drydock_route_"+project.ID); err != nil {
		t.Fatal(err)
	}
	snapshot, err = state.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Projects[0].Route == nil || snapshot.Projects[0].Route.Host != "mirrored.example.com" {
		t.Fatalf("route not mirrored: %+v", snapshot.Projects[0])
	}

	cfg, _ := d.GetBuildConfig(ctx, project.ID)
	cfg.InstallCmd = "npm ci"
	if err := d.SaveBuildConfig(ctx, *cfg); err != nil {
		t.Fatal(err)
	}
	snapshot, err = state.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Projects[0].Build.InstallCmd != "npm ci" {
		t.Fatalf("build not mirrored: %+v", snapshot.Projects[0].Build)
	}
}
