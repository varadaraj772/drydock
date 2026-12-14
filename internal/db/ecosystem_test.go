package db_test

import (
	"context"
	"errors"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
)

func TestProjectSourceTypeAndRegistry(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "API", "api", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	if project.SourceType != db.SourceGit {
		t.Fatalf("source type = %q, want git", project.SourceType)
	}
	project.SourceType = db.SourceImage
	project.ImageRef = "ghcr.io/example/api:1.2.3"
	project.RegistryID = "reg_1"
	if err := d.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.SourceType != db.SourceImage || got.ImageRef != project.ImageRef || got.RegistryID != "reg_1" {
		t.Fatalf("project source not persisted: %+v", got)
	}
}

func TestMemberProjectListingIncludesSourceFields(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Member App", "member-app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	project.SourceType = db.SourceImage
	project.ImageRef = "ghcr.io/example/member:1"
	if err := d.UpdateProject(ctx, project); err != nil {
		t.Fatal(err)
	}
	user, err := d.CreateUser(ctx, "member@example.com", "Member", "hash", "member")
	if err != nil {
		t.Fatal(err)
	}
	if err := d.AddProjectMember(ctx, project.ID, user.ID, "member"); err != nil {
		t.Fatal(err)
	}
	projects, err := d.ListProjectsForUser(ctx, user.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 1 {
		t.Fatalf("projects = %d, want 1", len(projects))
	}
	if projects[0].SourceType != db.SourceImage || projects[0].ImageRef != project.ImageRef {
		t.Fatalf("source fields missing from member listing: %+v", projects[0])
	}
}

func TestRegistryLifecycle(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	record := &db.Registry{
		ID: "reg_test", Name: "ghcr", Host: "ghcr.io", Username: "owner",
		PasswordEnc: []byte("ciphertext"),
	}
	if err := d.CreateRegistry(ctx, record); err != nil {
		t.Fatal(err)
	}
	got, err := d.GetRegistry(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Host != "ghcr.io" || got.Username != "owner" {
		t.Fatalf("unexpected registry: %+v", got)
	}
	got.Host = "registry.example.com"
	if err := d.UpdateRegistry(ctx, got); err != nil {
		t.Fatal(err)
	}
	list, err := d.ListRegistries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Host != "registry.example.com" {
		t.Fatalf("unexpected registries: %+v", list)
	}
	if err := d.DeleteRegistry(ctx, record.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetRegistry(ctx, record.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("registry still present: %v", err)
	}
}

func TestNotificationTargetLifecycle(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	target := &db.NotificationTarget{
		ID: "ntf_test", Name: "ops", Kind: "slack", URLEnc: []byte("ciphertext"), Enabled: true,
	}
	if err := d.CreateNotificationTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	enabled, err := d.ListEnabledNotificationTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(enabled) != 1 || enabled[0].Name != "ops" {
		t.Fatalf("unexpected enabled targets: %+v", enabled)
	}
	target.Enabled = false
	if err := d.UpdateNotificationTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	enabled, err = d.ListEnabledNotificationTargets(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(enabled) != 0 {
		t.Fatalf("disabled target still enabled: %+v", enabled)
	}
	if err := d.DeleteNotificationTarget(ctx, target.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetNotificationTarget(ctx, target.ID); !errors.Is(err, db.ErrNotFound) {
		t.Fatalf("target still present: %v", err)
	}
}
