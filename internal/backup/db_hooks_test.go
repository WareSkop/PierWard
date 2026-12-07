package backup

import (
	"slices"
	"strings"
	"testing"

	"pierward/internal/protocol"
	"pierward/internal/runtime"
)

func TestParseEnvMapAndResolveStrategies(t *testing.T) {
	env := ParseEnvMap(`
# comment
POSTGRES_USER=pgadmin
export POSTGRES_PASSWORD="s3cr3t=value"
QUOTED='single'
INVALID_LINE
`)
	if env["POSTGRES_USER"] != "pgadmin" || env["POSTGRES_PASSWORD"] != "s3cr3t=value" || env["QUOTED"] != "single" {
		t.Fatalf("unexpected env map: %+v", env)
	}

	containers := []runtime.ContainerInfo{
		{ID: "c1", Name: "stack-db-1", Service: "db"},
		{ID: "c2", Name: "stack-app-1", Service: "app"},
	}
	inspects := map[string]runtime.ContainerInspect{
		"c1": {
			ID: "c1",
			Labels: map[string]string{
				"pierward.backup.strategy":        "dump",
				"pierward.backup.db.type":         "postgres",
				"pierward.backup.db.user":         "postgres",
				"pierward.backup.db.password_env": "POSTGRES_PASSWORD",
				"pierward.backup.exclude_volume":  "true",
			},
		},
	}
	overrides := []protocol.BackupServiceStrategy{
		{Service: "db", DBName: "appdb"},
		{Service: "app", Strategy: "stop"},
	}
	got := ResolveServiceStrategies(containers, inspects, overrides)
	if got["db"].Strategy != "dump" || got["db"].DBName != "appdb" || !got["db"].ExcludeVolume {
		t.Fatalf("unexpected merged db strategy: %+v", got["db"])
	}
	if got["app"].Strategy != "stop" {
		t.Fatalf("unexpected app override: %+v", got["app"])
	}
}

func TestBuildDBDumpCommandsUncompressed(t *testing.T) {
	envMap := map[string]string{
		"POSTGRES_PASSWORD":          "pgpass",
		"MARIADB_ROOT_PASSWORD":      "mdpass",
		"MONGO_INITDB_ROOT_PASSWORD": "mgpass",
		"REDIS_PASSWORD":             "rdpass",
	}

	cases := []struct {
		name         string
		spec         protocol.BackupServiceStrategy
		wantBin      string
		wantFilename string
		wantEnv      string
		wantFlag     string
	}{
		{
			name:         "postgres all",
			spec:         protocol.BackupServiceStrategy{Service: "pg", DBType: "postgres", DBName: "all"},
			wantBin:      "pg_dumpall",
			wantFilename: "mystack/pg.sql",
			wantEnv:      "PGPASSWORD=pgpass",
		},
		{
			name:         "postgres single",
			spec:         protocol.BackupServiceStrategy{Service: "pg", DBType: "postgres", DBUser: "app", DBName: "nextcloud"},
			wantBin:      "pg_dump",
			wantFilename: "mystack/pg.sql",
			wantEnv:      "PGPASSWORD=pgpass",
			wantFlag:     "--format=plain",
		},
		{
			name:         "mariadb",
			spec:         protocol.BackupServiceStrategy{Service: "db", DBType: "mariadb"},
			wantBin:      "mariadb-dump",
			wantFilename: "mystack/db.sql",
			wantEnv:      "MYSQL_PWD=mdpass",
			wantFlag:     "--single-transaction",
		},
		{
			name:         "mysql",
			spec:         protocol.BackupServiceStrategy{Service: "db", DBType: "mysql", DBName: "shop"},
			wantBin:      "mysqldump",
			wantFilename: "mystack/db.sql",
			wantEnv:      "MYSQL_PWD=mdpass",
			wantFlag:     "--single-transaction",
		},
		{
			name:         "sqlite",
			spec:         protocol.BackupServiceStrategy{Service: "db", DBType: "sqlite", DBPath: "/data/app.db"},
			wantBin:      "sqlite3",
			wantFilename: "mystack/db.sql",
			wantFlag:     ".dump",
		},
		{
			name:         "mongodb",
			spec:         protocol.BackupServiceStrategy{Service: "mongo", DBType: "mongodb", DBUser: "root"},
			wantBin:      "mongodump",
			wantFilename: "mystack/mongo.archive",
			wantFlag:     "--archive",
		},
		{
			name:         "redis",
			spec:         protocol.BackupServiceStrategy{Service: "cache", DBType: "redis"},
			wantBin:      "redis-cli",
			wantFilename: "mystack/cache.rdb",
			wantEnv:      "REDISCLI_AUTH=rdpass",
			wantFlag:     "--rdb",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cmd, env, fname, err := BuildDBDumpCommand("mystack", tc.spec, envMap)
			if err != nil {
				t.Fatalf("BuildDBDumpCommand failed: %v", err)
			}
			if cmd[0] != tc.wantBin || fname != tc.wantFilename {
				t.Fatalf("got cmd=%v fname=%q, want bin=%q fname=%q", cmd, fname, tc.wantBin, tc.wantFilename)
			}
			if tc.wantFlag != "" && !slices.Contains(cmd, tc.wantFlag) {
				t.Fatalf("expected flag %q in %v", tc.wantFlag, cmd)
			}
			if tc.wantEnv != "" && !slices.Contains(env, tc.wantEnv) {
				t.Fatalf("expected env %q in %v", tc.wantEnv, env)
			}
			// Invariant #5: Never compress before restic
			for _, a := range cmd {
				if strings.Contains(strings.ToLower(a), "gzip") {
					t.Fatalf("unexpected compression flag %q in %v", a, cmd)
				}
			}
		})
	}

	// Error paths
	if _, _, _, err := BuildDBDumpCommand("s", protocol.BackupServiceStrategy{}, nil); err == nil {
		t.Fatal("expected error for empty service")
	}
	if _, _, _, err := BuildDBDumpCommand("s", protocol.BackupServiceStrategy{Service: "db", DBType: "sqlite"}, nil); err == nil {
		t.Fatal("expected error for sqlite without db_path")
	}
	if _, _, _, err := BuildDBDumpCommand("s", protocol.BackupServiceStrategy{Service: "db", DBType: "oracle"}, nil); err == nil {
		t.Fatal("expected error for unsupported db_type")
	}
}

func TestComputeColdBackupStopOrder(t *testing.T) {
	compose := `
services:
  db:
    image: postgres:16
  api:
    image: myapi
    depends_on:
      - db
  web:
    image: myweb
    depends_on:
      api:
        condition: service_healthy
`
	containers := []runtime.ContainerInfo{
		{ID: "1", Name: "db-1", Service: "db"},
		{ID: "2", Name: "api-1", Service: "api"},
		{ID: "3", Name: "web-1", Service: "web"},
	}
	stopOrder, startOrder := ComputeColdBackupStopOrder(compose, containers)
	if len(stopOrder) != 3 || stopOrder[0].Service != "web" || stopOrder[1].Service != "api" || stopOrder[2].Service != "db" {
		t.Fatalf("unexpected stop order: %+v", stopOrder)
	}
	if startOrder[0].Service != "db" || startOrder[1].Service != "api" || startOrder[2].Service != "web" {
		t.Fatalf("unexpected start order: %+v", startOrder)
	}

	// Cyclic depends_on must not hang or panic
	cyclic := `
services:
  a:
    depends_on: [b]
  b:
    depends_on: [a]
`
	s, st := ComputeColdBackupStopOrder(cyclic, []runtime.ContainerInfo{{ID: "a", Service: "a"}, {ID: "b", Service: "b"}})
	if len(s) != 2 || len(st) != 2 {
		t.Fatalf("cyclic order failed: %d / %d", len(s), len(st))
	}
}
