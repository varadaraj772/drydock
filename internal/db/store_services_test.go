package db_test

import (
	"context"
	"strings"
	"testing"

	"github.com/varadaraj772/drydock/internal/db"
)

func TestServiceLinksAndCascade(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	project, err := d.CreateProject(ctx, "Service App", "service-app", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	service := &db.Service{
		Name: "cache", Engine: db.ServiceRedis, Image: "redis:8-alpine",
		PasswordEnc: []byte{1, 2, 3}, DatabaseName: "0",
	}
	if err := d.CreateService(ctx, service); err != nil {
		t.Fatal(err)
	}
	if service.ID == "" || service.VolumeName == "" {
		t.Fatalf("service defaults = %+v", service)
	}
	if service.VolumeName != "drydock_svc_"+strings.TrimPrefix(service.ID, "svc_")+"_data" {
		t.Fatalf("volume = %q", service.VolumeName)
	}
	got, err := d.GetServiceByName(ctx, "cache")
	if err != nil || got.ID != service.ID {
		t.Fatalf("get by name = %+v err=%v", got, err)
	}
	if err := d.LinkService(ctx, project.ID, service.ID); err != nil {
		t.Fatal(err)
	}
	linked, err := d.ListProjectServices(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(linked) != 1 || linked[0].ID != service.ID {
		t.Fatalf("linked services = %+v", linked)
	}
	has, err := d.HasServiceLinks(ctx, project.ID)
	if err != nil || !has {
		t.Fatalf("has links = %v err=%v", has, err)
	}
	if err := d.UnlinkService(ctx, project.ID, service.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.LinkService(ctx, project.ID, service.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteProject(ctx, project.ID); err != nil {
		t.Fatal(err)
	}
	projects, err := d.ListServiceProjects(ctx, service.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(projects) != 0 {
		t.Fatalf("service links survived project delete: %v", projects)
	}
	if err := d.DeleteService(ctx, service.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := d.GetService(ctx, service.ID); err == nil {
		t.Fatal("service survived delete")
	}
}
