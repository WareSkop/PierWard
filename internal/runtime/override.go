package runtime

import (
	"bytes"
	"sort"

	"gopkg.in/yaml.v3"
)

type overrideDoc struct {
	Services map[string]overrideService `yaml:"services,omitempty"`
	Networks map[string]overrideNetwork `yaml:"networks,omitempty"`
}

type overrideService struct {
	Networks map[string]overrideServiceNet `yaml:"networks,omitempty"`
	Labels   map[string]string             `yaml:"labels,omitempty"`
}

type overrideServiceNet struct {
	IPv4Address string `yaml:"ipv4_address,omitempty"`
}

type overrideNetwork struct {
	External bool `yaml:"external"`
}

// GenerateOverrideYAML deterministically generates compose.pierward.yaml from managed network assignments and labels.
// Returns "" if no managed extensions exist.
func GenerateOverrideYAML(assignments map[string][]NetworkAssignment, labels map[string]map[string]string) (string, error) {
	doc := overrideDoc{
		Services: make(map[string]overrideService),
		Networks: make(map[string]overrideNetwork),
	}

	serviceSet := make(map[string]struct{})
	for svc := range assignments {
		serviceSet[svc] = struct{}{}
	}
	for svc := range labels {
		serviceSet[svc] = struct{}{}
	}
	if len(serviceSet) == 0 {
		return "", nil
	}

	services := make([]string, 0, len(serviceSet))
	for svc := range serviceSet {
		services = append(services, svc)
	}
	sort.Strings(services)

	hasContent := false
	for _, svc := range services {
		osvc := overrideService{}
		if nets := assignments[svc]; len(nets) > 0 {
			osvc.Networks = make(map[string]overrideServiceNet)
			for _, na := range nets {
				if na.Network == "" {
					continue
				}
				hasContent = true
				osvc.Networks[na.Network] = overrideServiceNet{
					IPv4Address: na.IPv4Address,
				}
				doc.Networks[na.Network] = overrideNetwork{External: true}
			}
		}
		if lbls := labels[svc]; len(lbls) > 0 {
			hasContent = true
			osvc.Labels = lbls
		}
		if len(osvc.Networks) > 0 || len(osvc.Labels) > 0 {
			doc.Services[svc] = osvc
		}
	}

	if !hasContent {
		return "", nil
	}

	var buf bytes.Buffer
	buf.WriteString("# Automatisch von PierWard generiert — nicht manuell bearbeiten.\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return "", err
	}
	_ = enc.Close()
	return buf.String(), nil
}
