package db_test

import (
	"context"
	"testing"
)

func TestEnvKeyMetadata(t *testing.T) {
	d := openTestDB(t)
	ctx := context.Background()
	p, _ := d.CreateProject(ctx, "EnvKeys", "env-keys", "", "main", "")

	if err := d.RestoreEnvKey(ctx, p.ID, "PLACEHOLDER", true); err != nil {
		t.Fatal(err)
	}
	keys, err := d.ListEnvKeys(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 || keys[0].Key != "PLACEHOLDER" || !keys[0].IsBuildTime {
		t.Fatalf("keys = %+v", keys)
	}

	if err := d.PutEnvVar(ctx, p.ID, "WITH_VALUE", []byte{1, 2}, false); err != nil {
		t.Fatal(err)
	}
	keys, _ = d.ListEnvKeys(ctx, p.ID)
	if len(keys) != 2 {
		t.Fatalf("keys = %+v", keys)
	}

	if err := d.DeleteEnvVar(ctx, p.ID, "PLACEHOLDER"); err != nil {
		t.Fatal(err)
	}
	if err := d.DeleteEnvVar(ctx, p.ID, "WITH_VALUE"); err != nil {
		t.Fatal(err)
	}
	keys, _ = d.ListEnvKeys(ctx, p.ID)
	if len(keys) != 0 {
		t.Fatalf("metadata survived delete: %+v", keys)
	}
}
