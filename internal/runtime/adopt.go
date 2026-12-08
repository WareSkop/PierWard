package runtime

import (
	"bytes"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// BuildAdoptPreview reconstructs a portable compose.yaml, .env, env-file hints,
// image-default hints, resolved-value hints, and a manual migration checklist
// from one or more inspected containers.
func BuildAdoptPreview(stackName string, containers []ContainerInspect, existingNetworks []NetworkInfo) AdoptPreviewResult {
	res := AdoptPreviewResult{}
	if len(containers) == 0 {
		return res
	}

	if strings.TrimSpace(stackName) == "" {
		for _, c := range containers {
			if c.ComposeProject != "" {
				stackName = c.ComposeProject
				break
			}
		}
		if strings.TrimSpace(stackName) == "" {
			stackName = containers[0].Name
		}
	}
	res.StackName = sanitizeAdoptIdentifier(stackName, "adopted-stack")

	existingNetMap := make(map[string]NetworkInfo, len(existingNetworks))
	for _, n := range existingNetworks {
		existingNetMap[n.Name] = n
	}

	// Derive unique service names for all containers.
	svcNames := make([]string, len(containers))
	usedSvc := make(map[string]int, len(containers))
	for i, c := range containers {
		base := c.ComposeService
		if base == "" {
			base = c.Name
		}
		base = sanitizeAdoptIdentifier(base, fmt.Sprintf("service-%d", i+1))
		if count, exists := usedSvc[base]; exists {
			usedSvc[base] = count + 1
			svcNames[i] = fmt.Sprintf("%s-%d", base, count+1)
		} else {
			usedSvc[base] = 1
			svcNames[i] = base
		}
	}

	// Parse env vars per container and detect key collisions across services.
	type parsedSvcEnv struct {
		extracted []AdoptEnvVar
		defaults  []AdoptEnvVar
	}
	perSvcEnv := make([]parsedSvcEnv, len(containers))
	keyValues := make(map[string]map[string]bool) // key -> set of values

	for i, c := range containers {
		svc := svcNames[i]
		imgMap := parseEnvSlice(c.ImageEnv)
		cOrder, cMap := parseEnvSliceOrdered(c.Env)

		for _, k := range cOrder {
			v := cMap[k]
			imgVal, inImg := imgMap[k]
			if inImg && imgVal == v {
				perSvcEnv[i].defaults = append(perSvcEnv[i].defaults, AdoptEnvVar{
					Key:     k,
					Value:   v,
					Service: svc,
					Source:  "image_default",
				})
				continue
			}
			perSvcEnv[i].extracted = append(perSvcEnv[i].extracted, AdoptEnvVar{
				Key:     k,
				Value:   v,
				Service: svc,
				Source:  "container",
			})
			if keyValues[k] == nil {
				keyValues[k] = make(map[string]bool)
			}
			keyValues[k][v] = true
		}

		// Also include image keys not present in Container.Env as image defaults.
		imgOrder, _ := parseEnvSliceOrdered(c.ImageEnv)
		for _, k := range imgOrder {
			if _, ok := cMap[k]; !ok {
				perSvcEnv[i].defaults = append(perSvcEnv[i].defaults, AdoptEnvVar{
					Key:     k,
					Value:   imgMap[k],
					Service: svc,
					Source:  "image_default",
				})
			}
		}
	}

	// Build .env lines and per-service environment mappings.
	envFileOrder := make([]string, 0)
	envFileVals := make(map[string]string)
	svcEnvMappings := make([]map[string]string, len(containers))

	for i := range containers {
		svc := svcNames[i]
		svcEnvMappings[i] = make(map[string]string, len(perSvcEnv[i].extracted))
		for _, ev := range perSvcEnv[i].extracted {
			envKey := ev.Key
			if len(keyValues[ev.Key]) > 1 {
				envKey = strings.ToUpper(strings.ReplaceAll(svc, "-", "_")) + "_" + ev.Key
			}
			if _, exists := envFileVals[envKey]; !exists {
				envFileOrder = append(envFileOrder, envKey)
				envFileVals[envKey] = ev.Value
			}
			svcEnvMappings[i][ev.Key] = fmt.Sprintf("${%s}", envKey)
			res.ExtractedEnv = append(res.ExtractedEnv, ev)
		}
		res.ImageDefaultEnv = append(res.ImageDefaultEnv, perSvcEnv[i].defaults...)
	}

	if len(envFileOrder) > 0 {
		var envBuf strings.Builder
		for _, k := range envFileOrder {
			envBuf.WriteString(k)
			envBuf.WriteByte('=')
			envBuf.WriteString(formatEnvValue(envFileVals[k]))
			envBuf.WriteByte('\n')
		}
		res.EnvPlaintext = envBuf.String()
	}

	// Track top-level external volumes and networks.
	extVolumes := make(map[string]bool)
	extNetworks := make(map[string]bool)
	seenResolved := make(map[string]bool)
	addResolvedHint := func(item AdoptManualItem) {
		key := item.Code + "|" + item.Service + "|" + item.Description
		if seenResolved[key] {
			return
		}
		seenResolved[key] = true
		res.ResolvedHints = append(res.ResolvedHints, item)
	}

	servicesNode := &yaml.Node{Kind: yaml.MappingNode}

	for i, c := range containers {
		svc := svcNames[i]
		svcNode := buildServiceYAMLNode(c, svc, svcEnvMappings[i], extVolumes, extNetworks, existingNetMap)
		addYAMLKV(servicesNode, svc, svcNode)

		// .env file path hint per container
		res.EnvFileHints = append(res.EnvFileHints, buildEnvFileHint(c))

		// Resolved runtime hints (ports, image tag, bind mounts, networks)
		if c.Image != "" {
			addResolvedHint(AdoptManualItem{
				Code:        "RESOLVED_IMAGE",
				Severity:    "info",
				Service:     svc,
				Title:       fmt.Sprintf("Image-Referenz (%s)", svc),
				Description: fmt.Sprintf("Aufgelöstes Image: %q. Falls in einer alten .env ein Platzhalter wie ${IMAGE_TAG} verwendet wurde, kann dieser im Compose-Editor wieder eingesetzt werden.", c.Image),
			})
		}
		for _, p := range c.Ports {
			if p.HostPort > 0 {
				addResolvedHint(AdoptManualItem{
					Code:        "RESOLVED_PORT",
					Severity:    "info",
					Service:     svc,
					Title:       fmt.Sprintf("Port-Mapping (%s)", svc),
					Description: fmt.Sprintf("Aufgelöster Port: %s:%d -> %d/%s. Falls über ${APP_PORT} o. ä. konfiguriert, bei Bedarf in compose.yaml/.env nachziehen.", nonEmptyOr(p.HostIP, "0.0.0.0"), p.HostPort, p.ContainerPort, nonEmptyOr(p.Protocol, "tcp")),
				})
			}
		}
		for _, m := range c.Mounts {
			if m.Type == "bind" {
				addResolvedHint(AdoptManualItem{
					Code:        "RESOLVED_BIND_MOUNT",
					Severity:    "info",
					Service:     svc,
					Title:       fmt.Sprintf("Bind-Mount (%s)", svc),
					Description: fmt.Sprintf("Host-Pfad %q -> %q. Optional in ./data/... unterhalb des Stack-Verzeichnisses verschieben für volle Host-Portabilität.", m.Source, m.Destination),
				})
			}
		}
	}

	rootNode := &yaml.Node{Kind: yaml.MappingNode}
	addYAMLKV(rootNode, "services", servicesNode)

	if len(extVolumes) > 0 {
		vols := sortedKeys(extVolumes)
		res.ExternalVolumes = vols
		volsNode := &yaml.Node{Kind: yaml.MappingNode}
		for _, v := range vols {
			vSpec := &yaml.Node{Kind: yaml.MappingNode}
			addYAMLBool(vSpec, "external", true)
			addYAMLString(vSpec, "name", v)
			addYAMLKV(volsNode, v, vSpec)
		}
		addYAMLKV(rootNode, "volumes", volsNode)
	}

	if len(extNetworks) > 0 {
		nets := sortedKeys(extNetworks)
		res.ExternalNetworks = nets
		netsNode := &yaml.Node{Kind: yaml.MappingNode}
		for _, n := range nets {
			nSpec := &yaml.Node{Kind: yaml.MappingNode}
			addYAMLBool(nSpec, "external", true)
			addYAMLString(nSpec, "name", n)
			addYAMLKV(netsNode, n, nSpec)
		}
		addYAMLKV(rootNode, "networks", netsNode)
	}

	var yamlBuf bytes.Buffer
	enc := yaml.NewEncoder(&yamlBuf)
	enc.SetIndent(2)
	if err := enc.Encode(rootNode); err == nil {
		res.ComposeYAML = yamlBuf.String()
	}
	_ = enc.Close()

	res.PortabilityWarnings = LintCompose(res.ComposeYAML)
	res.ManualChecklist = buildManualChecklist(containers, svcNames)

	return res
}

func buildServiceYAMLNode(
	c ContainerInspect,
	svc string,
	envMap map[string]string,
	extVolumes map[string]bool,
	extNetworks map[string]bool,
	existingNetMap map[string]NetworkInfo,
) *yaml.Node {
	svcNode := &yaml.Node{Kind: yaml.MappingNode}

	if c.Image != "" {
		addYAMLString(svcNode, "image", c.Image)
	}
	if c.Name != "" {
		addYAMLString(svcNode, "container_name", c.Name)
	}
	if c.Hostname != "" && !strings.HasPrefix(c.ID, c.Hostname) {
		addYAMLString(svcNode, "hostname", c.Hostname)
	}
	if c.User != "" {
		addYAMLString(svcNode, "user", c.User)
	}
	if c.WorkingDir != "" {
		addYAMLString(svcNode, "working_dir", c.WorkingDir)
	}
	if len(c.Entrypoint) > 0 {
		addYAMLStringSlice(svcNode, "entrypoint", c.Entrypoint)
	}
	if len(c.Cmd) > 0 {
		addYAMLStringSlice(svcNode, "command", c.Cmd)
	}
	if c.RestartPolicy != "" && c.RestartPolicy != "no" {
		rp := c.RestartPolicy
		if rp == "on-failure" && c.RestartMaxRetry > 0 {
			rp = fmt.Sprintf("on-failure:%d", c.RestartMaxRetry)
		}
		addYAMLString(svcNode, "restart", rp)
	}
	if c.Tty {
		addYAMLBool(svcNode, "tty", true)
	}
	if c.OpenStdin {
		addYAMLBool(svcNode, "stdin_open", true)
	}
	if c.StopSignal != "" {
		addYAMLString(svcNode, "stop_signal", c.StopSignal)
	}
	if c.Privileged {
		addYAMLBool(svcNode, "privileged", true)
	}
	if len(c.CapAdd) > 0 {
		addYAMLStringSlice(svcNode, "cap_add", c.CapAdd)
	}
	if len(c.CapDrop) > 0 {
		addYAMLStringSlice(svcNode, "cap_drop", c.CapDrop)
	}

	if len(c.Ports) > 0 {
		portStrings := make([]string, 0, len(c.Ports))
		for _, p := range c.Ports {
			if p.HostPort <= 0 {
				continue
			}
			var ps string
			if p.HostIP != "" && p.HostIP != "0.0.0.0" && p.HostIP != "::" {
				ps = fmt.Sprintf("%s:%d:%d", p.HostIP, p.HostPort, p.ContainerPort)
			} else {
				ps = fmt.Sprintf("%d:%d", p.HostPort, p.ContainerPort)
			}
			if p.Protocol != "" && p.Protocol != "tcp" {
				ps += "/" + p.Protocol
			}
			portStrings = append(portStrings, ps)
		}
		if len(portStrings) > 0 {
			addYAMLStringSlice(svcNode, "ports", portStrings)
		}
	}

	if len(c.Mounts) > 0 {
		volStrings := make([]string, 0, len(c.Mounts))
		for _, m := range c.Mounts {
			if m.Destination == "" {
				continue
			}
			switch m.Type {
			case "bind":
				entry := fmt.Sprintf("%s:%s", m.Source, m.Destination)
				if !m.RW {
					entry += ":ro"
				}
				volStrings = append(volStrings, entry)
			case "volume":
				volName := m.Name
				if volName == "" {
					volName = filepath.Base(m.Source)
				}
				if volName != "" {
					extVolumes[volName] = true
					entry := fmt.Sprintf("%s:%s", volName, m.Destination)
					if !m.RW {
						entry += ":ro"
					}
					volStrings = append(volStrings, entry)
				}
			}
		}
		if len(volStrings) > 0 {
			addYAMLStringSlice(svcNode, "volumes", volStrings)
		}
	}

	if len(c.Tmpfs) > 0 {
		tmpfsPaths := make([]string, 0, len(c.Tmpfs))
		for dst, opts := range c.Tmpfs {
			if opts != "" {
				tmpfsPaths = append(tmpfsPaths, dst+":"+opts)
			} else {
				tmpfsPaths = append(tmpfsPaths, dst)
			}
		}
		sort.Strings(tmpfsPaths)
		addYAMLStringSlice(svcNode, "tmpfs", tmpfsPaths)
	}

	if len(envMap) > 0 {
		envNode := &yaml.Node{Kind: yaml.MappingNode}
		keys := make([]string, 0, len(envMap))
		for k := range envMap {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			addYAMLString(envNode, k, envMap[k])
		}
		addYAMLKV(svcNode, "environment", envNode)
	}

	if len(c.Devices) > 0 {
		devs := make([]string, 0, len(c.Devices))
		for _, d := range c.Devices {
			entry := fmt.Sprintf("%s:%s", d.PathOnHost, d.PathInContainer)
			if d.CgroupPermissions != "" && d.CgroupPermissions != "rwm" {
				entry += ":" + d.CgroupPermissions
			}
			devs = append(devs, entry)
		}
		addYAMLStringSlice(svcNode, "devices", devs)
	}

	if len(c.ExtraHosts) > 0 {
		addYAMLStringSlice(svcNode, "extra_hosts", c.ExtraHosts)
	}
	if len(c.DNS) > 0 {
		addYAMLStringSlice(svcNode, "dns", c.DNS)
	}
	if c.ShmSize > 0 && c.ShmSize != 67108864 { // ignore Docker default 64 MiB
		addYAMLString(svcNode, "shm_size", formatByteSize(c.ShmSize))
	}
	if c.MemoryBytes > 0 {
		addYAMLString(svcNode, "mem_limit", formatByteSize(c.MemoryBytes))
	}
	if c.NanoCPUs > 0 {
		addYAMLString(svcNode, "cpus", fmt.Sprintf("%.2f", float64(c.NanoCPUs)/1e9))
	}
	if len(c.SecurityOpt) > 0 {
		addYAMLStringSlice(svcNode, "security_opt", c.SecurityOpt)
	}
	if len(c.Sysctls) > 0 {
		sysNode := &yaml.Node{Kind: yaml.MappingNode}
		keys := make([]string, 0, len(c.Sysctls))
		for k := range c.Sysctls {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			addYAMLString(sysNode, k, c.Sysctls[k])
		}
		addYAMLKV(svcNode, "sysctls", sysNode)
	}

	if c.Healthcheck != nil && len(c.Healthcheck.Test) > 0 && c.Healthcheck.Test[0] != "NONE" {
		hcNode := &yaml.Node{Kind: yaml.MappingNode}
		addYAMLStringSlice(hcNode, "test", c.Healthcheck.Test)
		if c.Healthcheck.IntervalNs > 0 {
			addYAMLString(hcNode, "interval", time.Duration(c.Healthcheck.IntervalNs).String())
		}
		if c.Healthcheck.TimeoutNs > 0 {
			addYAMLString(hcNode, "timeout", time.Duration(c.Healthcheck.TimeoutNs).String())
		}
		if c.Healthcheck.StartPeriodNs > 0 {
			addYAMLString(hcNode, "start_period", time.Duration(c.Healthcheck.StartPeriodNs).String())
		}
		if c.Healthcheck.Retries > 0 {
			addYAMLInt(hcNode, "retries", c.Healthcheck.Retries)
		}
		addYAMLKV(svcNode, "healthcheck", hcNode)
	}

	if c.LogDriver != "" && c.LogDriver != "json-file" {
		logNode := &yaml.Node{Kind: yaml.MappingNode}
		addYAMLString(logNode, "driver", c.LogDriver)
		if len(c.LogOpts) > 0 {
			optsNode := &yaml.Node{Kind: yaml.MappingNode}
			keys := make([]string, 0, len(c.LogOpts))
			for k := range c.LogOpts {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				addYAMLString(optsNode, k, c.LogOpts[k])
			}
			addYAMLKV(logNode, "options", optsNode)
		}
		addYAMLKV(svcNode, "logging", logNode)
	}

	// Filter user labels (exclude internal compose labels).
	userLabels := make(map[string]string)
	for k, v := range c.Labels {
		if strings.HasPrefix(k, "com.docker.compose.") || strings.HasPrefix(k, "io.podman.compose.") {
			continue
		}
		userLabels[k] = v
	}
	if len(userLabels) > 0 {
		lblNode := &yaml.Node{Kind: yaml.MappingNode}
		keys := make([]string, 0, len(userLabels))
		for k := range userLabels {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			addYAMLString(lblNode, k, userLabels[k])
		}
		addYAMLKV(svcNode, "labels", lblNode)
	}

	// Network configuration
	if c.NetworkMode == "host" || c.NetworkMode == "none" || strings.HasPrefix(c.NetworkMode, "container:") {
		addYAMLString(svcNode, "network_mode", c.NetworkMode)
	} else if len(c.Networks) > 0 {
		netNames := make([]string, 0, len(c.Networks))
		for n := range c.Networks {
			netNames = append(netNames, n)
		}
		sort.Strings(netNames)

		// Skip declaring only the default "bridge" network unless it has custom IP/aliases.
		customNets := make([]string, 0, len(netNames))
		for _, n := range netNames {
			ep := c.Networks[n]
			if n == "bridge" && ep.IPAddress == "" && len(ep.Aliases) == 0 && len(netNames) == 1 {
				continue
			}
			customNets = append(customNets, n)
		}

		if len(customNets) > 0 {
			netsNode := &yaml.Node{Kind: yaml.MappingNode}
			for _, n := range customNets {
				if n != "bridge" && n != "host" && n != "none" {
					extNetworks[n] = true
				}
				ep := c.Networks[n]
				epNode := &yaml.Node{Kind: yaml.MappingNode}
				if ep.IPAddress != "" {
					if ni, ok := existingNetMap[n]; ok && ni.Subnet != "" {
						addYAMLString(epNode, "ipv4_address", ep.IPAddress)
					} else if n != "bridge" {
						addYAMLString(epNode, "ipv4_address", ep.IPAddress)
					}
				}
				if len(ep.Aliases) > 0 {
					var filteredAliases []string
					for _, al := range ep.Aliases {
						if al != "" && al != svc && !strings.HasPrefix(c.ID, al) {
							filteredAliases = append(filteredAliases, al)
						}
					}
					if len(filteredAliases) > 0 {
						addYAMLStringSlice(epNode, "aliases", filteredAliases)
					}
				}
				if ep.MacAddress != "" {
					addYAMLString(epNode, "mac_address", ep.MacAddress)
				}
				addYAMLKV(netsNode, n, epNode)
			}
			addYAMLKV(svcNode, "networks", netsNode)
		}
	}

	return svcNode
}

func buildEnvFileHint(c ContainerInspect) AdoptEnvFileHint {
	if c.ComposeEnvFile != "" {
		return AdoptEnvFileHint{
			Status:      "detected",
			Path:        c.ComposeEnvFile,
			ConfigFiles: c.ComposeConfigFiles,
			WorkingDir:  c.ComposeWorkingDir,
			Explanation: fmt.Sprintf("Compose-Label gefunden: %s (alle Laufzeit-Umgebungsvariablen wurden zusätzlich aus dem Container extrahiert).", c.ComposeEnvFile),
		}
	}
	if c.ComposeWorkingDir != "" {
		probable := filepath.Join(c.ComposeWorkingDir, ".env")
		return AdoptEnvFileHint{
			Status:      "probable",
			Path:        probable,
			ConfigFiles: c.ComposeConfigFiles,
			WorkingDir:  c.ComposeWorkingDir,
			Explanation: fmt.Sprintf("Kein explizites env_file-Label gesetzt, vermuteter Pfad im Compose-Arbeitsverzeichnis: %s. Alle aktiven Laufzeit-Variablen wurden direkt aus dem Container übernommen.", probable),
		}
	}
	return AdoptEnvFileHint{
		Status:      "unknown",
		Explanation: "Pfad der ursprünglichen .env-Datei ist unbekannt (Docker speichert bei `docker run --env-file` keinen Dateipfad). Alle an den Container übergebenen Laufzeit-Variablen (abzüglich der Image-Defaults) wurden automatisch extrahiert.",
	}
}

func buildManualChecklist(containers []ContainerInspect, svcNames []string) []AdoptManualItem {
	var items []AdoptManualItem

	for i, c := range containers {
		svc := svcNames[i]
		for _, m := range c.Mounts {
			if m.Type == "volume" && len(m.Name) == 64 && isHexString(m.Name) {
				items = append(items, AdoptManualItem{
					Code:        "ANONYMOUS_VOLUME",
					Severity:    "warning",
					Service:     svc,
					Title:       fmt.Sprintf("Anonymes Volume (%s)", svc),
					Description: fmt.Sprintf("Container nutzt das anonyme Volume %s (Ziel: %s). Es wird über external: true eingebunden; mittelfristig empfiehlt sich ein Umzug in ein benanntes Volume oder ./data/.", m.Name[:12], m.Destination),
				})
			}
		}
		if len(c.RepoDigests) == 0 && c.Image != "" {
			items = append(items, AdoptManualItem{
				Code:        "LOCAL_IMAGE_NO_DIGEST",
				Severity:    "warning",
				Service:     svc,
				Title:       fmt.Sprintf("Lokales Image ohne Registry-Digest (%s)", svc),
				Description: fmt.Sprintf("Image %q hat keinen RepoDigest (möglicherweise lokal per Dockerfile gebaut). `compose build` und automatische Registry-Updates stehen erst mit einem Registry-Image oder Build-Kontext zur Verfügung.", c.Image),
			})
		}
		if strings.HasPrefix(c.NetworkMode, "container:") {
			items = append(items, AdoptManualItem{
				Code:        "CONTAINER_NETWORK_MODE",
				Severity:    "critical",
				Service:     svc,
				Title:       fmt.Sprintf("Abhängiges Container-Netzwerk (%s)", svc),
				Description: fmt.Sprintf("network_mode=%q verweist auf einen alten Container. Beim Neuerstellen ändert sich die Container-ID — bitte auf `service:<name>` im selben Stack umstellen.", c.NetworkMode),
			})
		}
		if c.Privileged {
			items = append(items, AdoptManualItem{
				Code:        "PRIVILEGED_CONTAINER",
				Severity:    "warning",
				Service:     svc,
				Title:       fmt.Sprintf("Privilegierter Modus (%s)", svc),
				Description: "Der Container läuft mit `privileged: true`. Prüfe, ob dies weiterhin erforderlich ist.",
			})
		}
	}

	items = append(items,
		AdoptManualItem{
			Code:        "ENV_SUBSTITUTION_VARS",
			Severity:    "info",
			Title:       ".env-Platzhalter für Compose-Felder",
			Description: "Variablen aus einer alten .env-Datei, die nur für Compose-Ersetzungen genutzt wurden (z. B. ${APP_PORT} in ports oder ${TAG} im image), sieht Docker im laufenden Container nur noch als aufgelöste Endwerte. Prüfe die Hinweise oben und ergänze Platzhalter bei Bedarf manuell.",
		},
		AdoptManualItem{
			Code:        "UNMOUNTED_CONTAINER_FS",
			Severity:    "warning",
			Title:       "Ungemountete Änderungen im Container-Dateisystem",
			Description: "Dateien, die manuell per `docker exec` außerhalb von Volumes/Bind-Mounts im Container angelegt wurden, gehen beim Neuerstellen des Containers verloren.",
		},
		AdoptManualItem{
			Code:        "COMPOSE_METADATA_LOST",
			Severity:    "info",
			Title:       "Ursprüngliche Compose-Metadaten",
			Description: "`depends_on` (inkl. condition: service_healthy), `profiles`, YAML-Anker, Kommentare und `build:`-Kontexte werden von Docker nicht im Container gespeichert und müssen bei Bedarf ergänzt werden.",
		},
		AdoptManualItem{
			Code:        "CUTOVER_DOWNTIME",
			Severity:    "info",
			Title:       "Kurze Unterbrechung beim Umschalten",
			Description: "Während des Cutovers wird der alte Container gestoppt/umbenannt und der neue PierWard-Stack gestartet (keine Live-RAM-Migration). Bei Fehlern erfolgt ein automatischer Rollback auf den alten Container.",
		},
	)

	return items
}

func parseEnvSlice(env []string) map[string]string {
	_, m := parseEnvSliceOrdered(env)
	return m
}

func parseEnvSliceOrdered(env []string) ([]string, map[string]string) {
	order := make([]string, 0, len(env))
	m := make(map[string]string, len(env))
	for _, entry := range env {
		idx := strings.IndexByte(entry, '=')
		if idx <= 0 {
			continue
		}
		k := entry[:idx]
		v := entry[idx+1:]
		if _, exists := m[k]; !exists {
			order = append(order, k)
		}
		m[k] = v
	}
	return order, m
}

func formatEnvValue(val string) string {
	if val == "" {
		return `""`
	}
	needsQuote := strings.ContainsAny(val, " \t\n\r#$'\"\\")
	if !needsQuote {
		return val
	}
	if !strings.ContainsRune(val, '\'') && !strings.ContainsRune(val, '\n') {
		return "'" + val + "'"
	}
	escaped := strings.ReplaceAll(val, `\`, `\\`)
	escaped = strings.ReplaceAll(escaped, `"`, `\"`)
	escaped = strings.ReplaceAll(escaped, `$`, `\$`)
	escaped = strings.ReplaceAll(escaped, "\n", `\n`)
	return `"` + escaped + `"`
}

func sanitizeAdoptIdentifier(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	var b strings.Builder
	prevDash := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteByte(c)
			prevDash = false
		} else if (c == '-' || c == '_') && b.Len() > 0 && !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if out == "" {
		return fallback
	}
	return out
}

func isHexString(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return len(s) > 0
}

func formatByteSize(b int64) string {
	const (
		mib = 1024 * 1024
		gib = 1024 * mib
	)
	if b%gib == 0 {
		return fmt.Sprintf("%dg", b/gib)
	}
	if b%mib == 0 {
		return fmt.Sprintf("%dm", b/mib)
	}
	return fmt.Sprintf("%d", b)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nonEmptyOr(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}

func addYAMLKV(parent *yaml.Node, key string, val *yaml.Node) {
	parent.Content = append(parent.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key},
		val,
	)
}

func addYAMLString(parent *yaml.Node, key, val string) {
	addYAMLKV(parent, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: val})
}

func addYAMLBool(parent *yaml.Node, key string, val bool) {
	s := "false"
	if val {
		s = "true"
	}
	addYAMLKV(parent, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: s})
}

func addYAMLInt(parent *yaml.Node, key string, val int) {
	addYAMLKV(parent, key, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: fmt.Sprintf("%d", val)})
}

func addYAMLStringSlice(parent *yaml.Node, key string, vals []string) {
	seq := &yaml.Node{Kind: yaml.SequenceNode}
	for _, v := range vals {
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
	}
	addYAMLKV(parent, key, seq)
}
