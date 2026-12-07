package backup

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"gopkg.in/yaml.v3"
)

// ParseEnvMap parses .env file lines into a key-value map.
func ParseEnvMap(envContent string) map[string]string {
	out := make(map[string]string)
	for _, raw := range strings.Split(envContent, "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		val := strings.TrimSpace(line[idx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if key != "" {
			out[key] = val
		}
	}
	return out
}

// ResolveServiceStrategies merges pierward.backup.* container labels with explicit policy overrides.
func ResolveServiceStrategies(
	containers []runtime.ContainerInfo,
	inspects map[string]runtime.ContainerInspect,
	overrides []protocol.BackupServiceStrategy,
) map[string]protocol.BackupServiceStrategy {
	res := make(map[string]protocol.BackupServiceStrategy)

	for _, c := range containers {
		svc := strings.TrimSpace(c.Service)
		if svc == "" {
			svc = c.Name
		}
		if svc == "" {
			continue
		}
		ins, ok := inspects[c.ID]
		if !ok {
			continue
		}
		labels := ins.Labels
		if len(labels) == 0 {
			continue
		}
		strategy := strings.ToLower(strings.TrimSpace(labels["pierward.backup.strategy"]))
		dbType := strings.ToLower(strings.TrimSpace(labels["pierward.backup.db.type"]))
		if strategy == "" && dbType == "" {
			continue
		}
		if strategy == "" {
			strategy = "dump"
		}
		res[svc] = protocol.BackupServiceStrategy{
			Service:       svc,
			Strategy:      strategy,
			DBType:        dbType,
			DBUser:        strings.TrimSpace(labels["pierward.backup.db.user"]),
			DBPasswordEnv: strings.TrimSpace(labels["pierward.backup.db.password_env"]),
			DBName:        strings.TrimSpace(labels["pierward.backup.db.name"]),
			DBPath:        strings.TrimSpace(labels["pierward.backup.db.path"]),
			ExcludeVolume: strings.EqualFold(strings.TrimSpace(labels["pierward.backup.exclude_volume"]), "true"),
		}
	}

	for _, ov := range overrides {
		svc := strings.TrimSpace(ov.Service)
		if svc == "" {
			continue
		}
		cur := res[svc]
		cur.Service = svc
		if ov.Strategy != "" {
			cur.Strategy = strings.ToLower(strings.TrimSpace(ov.Strategy))
		}
		if ov.DBType != "" {
			cur.DBType = strings.ToLower(strings.TrimSpace(ov.DBType))
		}
		if ov.DBUser != "" {
			cur.DBUser = ov.DBUser
		}
		if ov.DBPasswordEnv != "" {
			cur.DBPasswordEnv = ov.DBPasswordEnv
		}
		if ov.DBName != "" {
			cur.DBName = ov.DBName
		}
		if ov.DBPath != "" {
			cur.DBPath = ov.DBPath
		}
		if ov.ExcludeVolume {
			cur.ExcludeVolume = true
		}
		if cur.Strategy == "" {
			cur.Strategy = "dump"
		}
		res[svc] = cur
	}
	return res
}

// BuildDBDumpCommand constructs an uncompressed database dump command and environment variables.
// Passwords are passed exclusively via environment variables where supported (never logged).
func BuildDBDumpCommand(stackName string, spec protocol.BackupServiceStrategy, envMap map[string]string) (cmd []string, env []string, stdinFilename string, err error) {
	svc := strings.TrimSpace(spec.Service)
	if svc == "" {
		return nil, nil, "", errors.New("service name is empty")
	}
	dbType := strings.ToLower(strings.TrimSpace(spec.DBType))
	if dbType == "" {
		return nil, nil, "", fmt.Errorf("db_type missing for service %q", svc)
	}

	lookupPass := func(fallbacks ...string) string {
		if spec.DBPasswordEnv != "" {
			if v := envMap[spec.DBPasswordEnv]; v != "" {
				return v
			}
		}
		for _, k := range fallbacks {
			if v := envMap[k]; v != "" {
				return v
			}
		}
		return ""
	}

	prefix := filepath.ToSlash(filepath.Join(stackName, svc))
	switch dbType {
	case "postgres", "postgresql":
		user := spec.DBUser
		if user == "" {
			user = envMap["POSTGRES_USER"]
		}
		if user == "" {
			user = "postgres"
		}
		dbName := strings.TrimSpace(spec.DBName)
		if dbName == "" || strings.EqualFold(dbName, "all") {
			cmd = []string{"pg_dumpall", "-U", user}
		} else {
			cmd = []string{"pg_dump", "-U", user, "--format=plain", "--no-owner", dbName}
		}
		if pass := lookupPass("POSTGRES_PASSWORD", "PGPASSWORD"); pass != "" {
			env = append(env, "PGPASSWORD="+pass)
		}
		return cmd, env, prefix + ".sql", nil

	case "mariadb", "mysql":
		bin := "mariadb-dump"
		if dbType == "mysql" {
			bin = "mysqldump"
		}
		user := spec.DBUser
		if user == "" {
			user = "root"
		}
		cmd = []string{bin, "--single-transaction", "--routines", "--triggers", "--events", "-u", user}
		dbName := strings.TrimSpace(spec.DBName)
		if dbName == "" || strings.EqualFold(dbName, "all") {
			cmd = append(cmd, "--all-databases")
		} else {
			cmd = append(cmd, dbName)
		}
		if pass := lookupPass("MARIADB_ROOT_PASSWORD", "MYSQL_ROOT_PASSWORD", "MARIADB_PASSWORD", "MYSQL_PASSWORD"); pass != "" {
			env = append(env, "MYSQL_PWD="+pass)
		}
		return cmd, env, prefix + ".sql", nil

	case "sqlite", "sqlite3":
		dbPath := strings.TrimSpace(spec.DBPath)
		if dbPath == "" {
			return nil, nil, "", fmt.Errorf("db_path is required for sqlite service %q", svc)
		}
		cmd = []string{"sqlite3", dbPath, ".dump"}
		return cmd, nil, prefix + ".sql", nil

	case "mongodb", "mongo":
		cmd = []string{"mongodump", "--archive", "--authenticationDatabase", "admin"}
		user := spec.DBUser
		if user == "" {
			user = envMap["MONGO_INITDB_ROOT_USERNAME"]
		}
		pass := lookupPass("MONGO_INITDB_ROOT_PASSWORD")
		if user != "" {
			cmd = append(cmd, "--username", user)
		}
		if pass != "" {
			cmd = append(cmd, "--password", pass)
		}
		if dbName := strings.TrimSpace(spec.DBName); dbName != "" && !strings.EqualFold(dbName, "all") {
			cmd = append(cmd, "--db", dbName)
		}
		return cmd, nil, prefix + ".archive", nil

	case "redis":
		cmd = []string{"redis-cli", "--no-auth-warning", "--rdb", "-"}
		if pass := lookupPass("REDIS_PASSWORD", "REDISCLI_AUTH"); pass != "" {
			env = append(env, "REDISCLI_AUTH="+pass)
		}
		return cmd, env, prefix + ".rdb", nil

	default:
		return nil, nil, "", fmt.Errorf("unsupported db_type %q for service %q", spec.DBType, svc)
	}
}

// ComputeColdBackupStopOrder orders containers so dependent apps stop before their dependencies (e.g. DBs),
// and startOrder reverses that sequence so databases start before dependent apps.
func ComputeColdBackupStopOrder(composeYAML string, containers []runtime.ContainerInfo) (stopOrder, startOrder []runtime.ContainerInfo) {
	if len(containers) == 0 {
		return nil, nil
	}

	var parsed struct {
		Services map[string]struct {
			DependsOn any `yaml:"depends_on"`
		} `yaml:"services"`
	}
	_ = yaml.Unmarshal([]byte(composeYAML), &parsed)

	deps := make(map[string][]string)
	for svcName, svc := range parsed.Services {
		switch d := svc.DependsOn.(type) {
		case []any:
			for _, item := range d {
				if s, ok := item.(string); ok && s != "" {
					deps[svcName] = append(deps[svcName], s)
				}
			}
		case map[string]any:
			for k := range d {
				if k != "" {
					deps[svcName] = append(deps[svcName], k)
				}
			}
		}
	}

	// Depth = longest dependency chain (apps depending on DB have higher depth than DB)
	memo := make(map[string]int)
	visiting := make(map[string]bool)
	var depthOf func(svc string) int
	depthOf = func(svc string) int {
		if d, ok := memo[svc]; ok {
			return d
		}
		if visiting[svc] {
			return 0 // Break cycle safely
		}
		visiting[svc] = true
		maxChild := 0
		for _, dep := range deps[svc] {
			cd := depthOf(dep) + 1
			if cd > maxChild {
				maxChild = cd
			}
		}
		delete(visiting, svc)
		memo[svc] = maxChild
		return maxChild
	}

	for _, c := range containers {
		svc := c.Service
		if svc == "" {
			svc = c.Name
		}
		depthOf(svc)
	}

	stopOrder = make([]runtime.ContainerInfo, len(containers))
	copy(stopOrder, containers)
	sort.SliceStable(stopOrder, func(i, j int) bool {
		si := stopOrder[i].Service
		if si == "" {
			si = stopOrder[i].Name
		}
		sj := stopOrder[j].Service
		if sj == "" {
			sj = stopOrder[j].Name
		}
		di, dj := memo[si], memo[sj]
		if di != dj {
			return di > dj // Higher depth (dependents) stop first
		}
		return stopOrder[i].Name < stopOrder[j].Name
	})

	startOrder = make([]runtime.ContainerInfo, len(stopOrder))
	for i := range stopOrder {
		startOrder[i] = stopOrder[len(stopOrder)-1-i]
	}
	return stopOrder, startOrder
}
