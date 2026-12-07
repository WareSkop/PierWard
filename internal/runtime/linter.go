package runtime

import (
	"fmt"
	"net/netip"
	"strings"

	"gopkg.in/yaml.v3"
)

type composeLinterDoc struct {
	Services map[string]struct {
		Volumes []any `yaml:"volumes"`
		Ports   []any `yaml:"ports"`
		Devices []any `yaml:"devices"`
	} `yaml:"services"`
}

// LintCompose checks a compose.yaml for portability hazards (absolute host paths, host IP bindings, device passthrough).
func LintCompose(composeYAML string) []PortabilityWarning {
	var doc composeLinterDoc
	if err := yaml.Unmarshal([]byte(composeYAML), &doc); err != nil {
		return nil
	}

	var warnings []PortabilityWarning
	for svcName, svc := range doc.Services {
		for _, v := range svc.Volumes {
			src := extractVolumeSource(v)
			if strings.HasPrefix(src, "/") {
				warnings = append(warnings, PortabilityWarning{
					Code:    "ABS_HOST_PATH",
					Service: svcName,
					Detail:  src,
					Message: fmt.Sprintf("Service %q nutzt absoluten Host-Pfad %q. Relative Pfade (./data/...) oder Named Volumes erleichtern Migration und Failover.", svcName, src),
				})
			}
		}
		for _, p := range svc.Ports {
			if hostIP := extractHostIPBinding(p); hostIP != "" {
				warnings = append(warnings, PortabilityWarning{
					Code:    "HOST_IP_BINDING",
					Service: svcName,
					Detail:  hostIP,
					Message: fmt.Sprintf("Service %q bindet fest an Host-IP %q. Auf einem anderen Zielserver existiert diese IP möglicherweise nicht.", svcName, hostIP),
				})
			}
		}
		for _, d := range svc.Devices {
			dev := fmt.Sprint(d)
			if dev != "" {
				warnings = append(warnings, PortabilityWarning{
					Code:    "DEVICE_PASSTHROUGH",
					Service: svcName,
					Detail:  dev,
					Message: fmt.Sprintf("Service %q nutzt Hardware-Device %q. Prüfe bei Migration, ob dieses Gerät auf dem Zielhost existiert.", svcName, dev),
				})
			}
		}
	}
	return warnings
}

func extractVolumeSource(v any) string {
	switch val := v.(type) {
	case string:
		parts := strings.Split(val, ":")
		if len(parts) >= 2 {
			return strings.TrimSpace(parts[0])
		}
	case map[string]any:
		if s, ok := val["source"].(string); ok {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func extractHostIPBinding(p any) string {
	switch val := p.(type) {
	case string:
		// e.g. "192.168.1.10:8080:80/tcp"
		clean := strings.Split(val, "/")[0]
		parts := strings.Split(clean, ":")
		if len(parts) == 3 {
			ipStr := strings.Trim(parts[0], "[]")
			if ip, err := netip.ParseAddr(ipStr); err == nil && !ip.IsUnspecified() {
				return ipStr
			}
		}
	case map[string]any:
		if ipStr, ok := val["host_ip"].(string); ok && ipStr != "" {
			if ip, err := netip.ParseAddr(ipStr); err == nil && !ip.IsUnspecified() {
				return ipStr
			}
		}
	}
	return ""
}
