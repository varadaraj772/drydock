package addons_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/varadaraj772/drydock/internal/addons"
	"github.com/varadaraj772/drydock/internal/crypto"
	"github.com/varadaraj772/drydock/internal/db"
	"github.com/varadaraj772/drydock/internal/secrets"
)

func TestPostgresDataPath(t *testing.T) {
	cases := []struct {
		image string
		want  string
	}{
		{"postgres:18-alpine", "/var/lib/postgresql"},
		{"postgres:18", "/var/lib/postgresql"},
		{"postgres:17-alpine", "/var/lib/postgresql/data"},
		{"postgres:16.4-alpine", "/var/lib/postgresql/data"},
		{"postgres:latest", "/var/lib/postgresql"},
	}
	for _, tc := range cases {
		if got := addons.DataPath(db.ServicePostgres, tc.image); got != tc.want {
			t.Errorf("%s data path = %q, want %q", tc.image, got, tc.want)
		}
	}
	if got := addons.DataPath(db.ServiceRedis, addons.DefaultRedisImage); got != "/data" {
		t.Fatalf("redis path = %q", got)
	}
	if got := addons.DataPath(db.ServiceMongoDB, addons.DefaultMongoImage); got != "/data/db" {
		t.Fatalf("mongo path = %q", got)
	}
}

func TestRedisAndMongoCommands(t *testing.T) {
	redis := addons.ContainerCommand(db.ServiceRedis, "secret", 512)
	joined := strings.Join(redis, " ")
	for _, want := range []string{"--appendonly yes", "--requirepass secret", "--maxmemory 512mb", "--maxmemory-policy allkeys-lru"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("redis command missing %q: %v", want, redis)
		}
	}
	if got := addons.ContainerCommand(db.ServiceRedis, "secret", 0); strings.Contains(strings.Join(got, " "), "--maxmemory") {
		t.Fatalf("redis added a memory cap without a limit: %v", got)
	}
	mongo := addons.ContainerCommand(db.ServiceMongoDB, "secret", 1024)
	if !strings.Contains(strings.Join(mongo, " "), "--wiredTigerCacheSizeGB 0.50") {
		t.Fatalf("mongo cache command = %v", mongo)
	}
	mongo = addons.ContainerCommand(db.ServiceMongoDB, "secret", 128)
	if !strings.Contains(strings.Join(mongo, " "), "--wiredTigerCacheSizeGB 0.25") {
		t.Fatalf("mongo cache floor = %v", mongo)
	}
	if addons.StopTimeout(db.ServiceMongoDB) != 60*time.Second {
		t.Fatal("mongo stop timeout is not 60s")
	}
	mongoSvc := &db.Service{ID: "svc_mongo", Name: "mongo", Engine: db.ServiceMongoDB, Image: "mongo:8", VolumeName: "drydock_svc_mongo_data"}
	mongoSpec := addons.ServiceSpec(mongoSvc, "secret", "drydock-internal")
	if mongoSpec.ConfigVolumeName != "drydock_svc_mongo_configdb" || mongoSpec.ConfigVolumeTarget != "/data/configdb" {
		t.Fatalf("mongo config volume = %+v", mongoSpec)
	}
}

func TestAppEnvAndServiceSpec(t *testing.T) {
	service := &db.Service{
		ID: "svc_1", Name: "primary-db", Engine: db.ServicePostgres,
		Image: "postgres:18-alpine", Username: "app", DatabaseName: "appdb",
		VolumeName: "drydock_svc_svc_1_data", MemoryLimitMB: 256, CPUCores: 0.5, PidsLimit: 64,
	}
	env := strings.Join(addons.AppEnv(service, "p@ss", true), "\n")
	for _, want := range []string{
		"DATABASE_URL=postgres://app:p%40ss@drydock-svc-primary-db:5432/appdb?sslmode=disable",
		"POSTGRES_HOST=drydock-svc-primary-db",
		"POSTGRES_PORT=5432",
		"POSTGRES_USER=app",
		"POSTGRES_PASSWORD=p@ss",
		"POSTGRES_DB=appdb",
		"SERVICE_PRIMARY_DB_URL=",
	} {
		if !strings.Contains(env, want) {
			t.Fatalf("app env missing %q:\n%s", want, env)
		}
	}
	spec := addons.ServiceSpec(service, "p@ss", "drydock-internal")
	if spec.VolumeTarget != "/var/lib/postgresql" || spec.MemoryBytes != 256<<20 ||
		spec.NanoCPUs != 500_000_000 || spec.PidsLimit != 64 || spec.ExposePort {
		t.Fatalf("service spec = %+v", spec)
	}
	if spec.StopTimeout != 10*time.Second {
		t.Fatalf("postgres stop timeout = %s", spec.StopTimeout)
	}
}

func TestBackupRestoreCommandConstruction(t *testing.T) {
	pg := &db.Service{Engine: db.ServicePostgres, Username: "app", DatabaseName: "appdb"}
	cmd, env := addons.BackupCommand(pg, "secret")
	if strings.Join(cmd, " ") != "pg_dump -U app -Fc appdb" || len(env) != 1 || env[0] != "PGPASSWORD=secret" {
		t.Fatalf("pg backup = %v env=%v", cmd, env)
	}
	cmd, env = addons.RestoreCommand(pg, "secret")
	if strings.Join(cmd, " ") != "pg_restore -U app -d appdb --clean --if-exists --no-owner" || env[0] != "PGPASSWORD=secret" {
		t.Fatalf("pg restore = %v env=%v", cmd, env)
	}
	redis := addons.RedisSaveCommand("secret")
	if strings.Join(redis, " ") != "redis-cli -a secret --no-auth-warning BGSAVE" {
		t.Fatalf("redis save = %v", redis)
	}
	mongo := &db.Service{Engine: db.ServiceMongoDB, Username: "root"}
	cmd, _ = addons.BackupCommand(mongo, "secret")
	if !strings.Contains(strings.Join(cmd, " "), "mongodump --username root --password secret --authenticationDatabase admin --archive --gzip") {
		t.Fatalf("mongo dump = %v", cmd)
	}
	cmd, _ = addons.RestoreCommand(mongo, "secret")
	if !strings.Contains(strings.Join(cmd, " "), "mongorestore --username root --password secret --authenticationDatabase admin --archive --gzip") {
		t.Fatalf("mongo restore = %v", cmd)
	}
}

func TestManagerEnvForProjectInjectsLinks(t *testing.T) {
	ctx := context.Background()
	d, err := db.Open(ctx, db.Options{Path: filepath.Join(t.TempDir(), "drydock.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	key := bytes.Repeat([]byte{5}, crypto.KeySize)
	cipher, err := crypto.NewCipher(key)
	if err != nil {
		t.Fatal(err)
	}
	managerSecrets := secrets.New(d, cipher)
	project, err := d.CreateProject(ctx, "Linked", "linked", "", "main", "")
	if err != nil {
		t.Fatal(err)
	}
	pgEnc, err := managerSecrets.SealInstance(secrets.ServicePasswordSecretName("svc_pg"), secrets.ServicePasswordKind, []byte("pgpass"))
	if err != nil {
		t.Fatal(err)
	}
	pg := &db.Service{ID: "svc_pg", Name: "pg", Engine: db.ServicePostgres, Image: "postgres:18-alpine",
		Username: "postgres", PasswordEnc: pgEnc, DatabaseName: "appdb", VolumeName: "vol_pg"}
	if err := d.CreateService(ctx, pg); err != nil {
		t.Fatal(err)
	}
	redisEnc, err := managerSecrets.SealInstance(secrets.ServicePasswordSecretName("svc_redis"), secrets.ServicePasswordKind, []byte("redpass"))
	if err != nil {
		t.Fatal(err)
	}
	redis := &db.Service{ID: "svc_redis", Name: "redis", Engine: db.ServiceRedis, Image: "redis:8-alpine",
		PasswordEnc: redisEnc, DatabaseName: "0", VolumeName: "vol_redis"}
	if err := d.CreateService(ctx, redis); err != nil {
		t.Fatal(err)
	}
	if err := d.LinkService(ctx, project.ID, pg.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.LinkService(ctx, project.ID, redis.ID); err != nil {
		t.Fatal(err)
	}
	manager := addons.New(d, nil, managerSecrets, nil)
	env, err := manager.EnvForProject(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	for _, want := range []string{
		"DATABASE_URL=postgres://postgres:pgpass@drydock-svc-pg:5432/appdb",
		"REDIS_URL=redis://:redpass@drydock-svc-redis:6379/0",
		"SERVICE_PG_HOST=drydock-svc-pg",
		"SERVICE_REDIS_HOST=drydock-svc-redis",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("linked env missing %q:\n%s", want, joined)
		}
	}
}
