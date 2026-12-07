package updater

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"pierward/internal/protocol"
	"pierward/internal/runtime"

	"gopkg.in/yaml.v3"
)

// Engine checks OCI image digests and applies policy-driven updates with automatic healthcheck rollback.
type Engine struct {
	Registry           *RegistryClient
	Adapter            runtime.RuntimeAdapter
	Logger             *slog.Logger
	HealthPollInterval time.Duration
}

// NewEngine creates an updater Engine with safe defaults.
func NewEngine(registry *RegistryClient, adapter runtime.RuntimeAdapter, logger *slog.Logger, pollInterval time.Duration) *Engine {
	if registry == nil {
		registry = NewRegistryClient()
	}
	if logger == nil {
		logger = slog.Default()
	}
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	return &Engine{
		Registry:           registry,
		Adapter:            adapter,
		Logger:             logger,
		HealthPollInterval: pollInterval,
	}
}

// CheckStackUpdates inspects running stack containers and compares local RepoDigests with remote OCI manifests.
func (e *Engine) CheckStackUpdates(ctx context.Context, req protocol.UpdateCheckPayload) (protocol.UpdateCheckResult, error) {
	res := protocol.UpdateCheckResult{
		StackName: req.StackName,
		CheckedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if e.Adapter == nil {
		return res, fmt.Errorf("runtime adapter is nil")
	}
	info, err := e.Adapter.Info(ctx)
	if err != nil {
		return res, fmt.Errorf("query runtime info: %w", err)
	}
	containers, err := e.Adapter.ListContainers(ctx, req.StackName)
	if err != nil {
		return res, fmt.Errorf("list containers for %q: %w", req.StackName, err)
	}

	excluded := toSet(req.ExcludeServices)
	for _, c := range containers {
		svc := serviceNameOf(c)
		cand := protocol.ServiceUpdateCandidate{
			ServiceName: svc,
			ContainerID: c.ID,
			ImageRef:    c.Image,
		}
		if excluded[svc] {
			cand.Skipped = true
			cand.SkipReason = "excluded_service"
			res.Services = append(res.Services, cand)
			continue
		}

		ins, iErr := e.Adapter.InspectContainer(ctx, c.ID)
		if iErr != nil {
			cand.Error = iErr.Error()
			res.Services = append(res.Services, cand)
			continue
		}
		imgRefStr := ins.Image
		if imgRefStr == "" {
			imgRefStr = c.Image
		}
		cand.ImageRef = imgRefStr
		cand.LocalDigest = extractDigest(ins.RepoDigests)

		parsed, pErr := ParseImageRef(imgRefStr)
		if pErr != nil {
			cand.Error = pErr.Error()
			res.Services = append(res.Services, cand)
			continue
		}
		if parsed.Digest != "" && parsed.Tag == "" {
			cand.Skipped = true
			cand.SkipReason = "pinned_digest"
			cand.LocalDigest = parsed.Digest
			cand.RemoteDigest = parsed.Digest
			res.Services = append(res.Services, cand)
			continue
		}

		creds := findCredentials(parsed.Registry, req.Credentials)
		targetRef := parsed
		if req.TagStrategy != "" && req.TagStrategy != "same_tag" && parsed.Tag != "" {
			if tags, tErr := e.Registry.ListTags(ctx, parsed, creds); tErr == nil {
				nextTag := SelectNextTag(parsed.Tag, tags, req.TagStrategy, req.AllowPrerelease)
				if nextTag != "" && nextTag != parsed.Tag {
					targetRef.Tag = nextTag
					cand.TargetImageRef = parsed.WithTag(nextTag)
				}
			}
		}

		remoteDigest, rErr := e.Registry.ResolveDigest(ctx, targetRef, info.OS, info.Arch, creds)
		if rErr != nil {
			cand.Error = rErr.Error()
			res.Services = append(res.Services, cand)
			continue
		}
		cand.RemoteDigest = remoteDigest
		if cand.TargetImageRef == "" {
			cand.TargetImageRef = cand.ImageRef
		}
		if cand.LocalDigest == "" || cand.LocalDigest != remoteDigest || cand.TargetImageRef != cand.ImageRef {
			cand.UpdateAvailable = true
		}
		res.Services = append(res.Services, cand)
	}
	return res, nil
}

// ApplyStackUpdates pulls new images, redeploys the stack, waits for healthchecks,
// and rolls back failed services to their prior RepoDigest if AutoRollback is enabled.
func (e *Engine) ApplyStackUpdates(ctx context.Context, req protocol.UpdateApplyPayload) (protocol.UpdateApplyResult, error) {
	started := time.Now()
	res := protocol.UpdateApplyResult{StackName: req.StackName}
	if e.Adapter == nil {
		return res, fmt.Errorf("runtime adapter is nil")
	}

	containers, err := e.Adapter.ListContainers(ctx, req.StackName)
	if err != nil {
		return res, fmt.Errorf("list containers: %w", err)
	}

	targetSet := toSet(req.Services)
	excluded := toSet(req.ExcludeServices)

	type svcBaseline struct {
		container  runtime.ContainerInfo
		oldDigest  string
		oldImageID string
		imageRef   string
	}
	baselines := make(map[string]svcBaseline)
	for _, c := range containers {
		svc := serviceNameOf(c)
		if excluded[svc] {
			res.Outcomes = append(res.Outcomes, protocol.ServiceUpdateOutcome{
				ServiceName: svc,
				ImageRef:    c.Image,
				Status:      "skipped",
				Message:     "excluded_service",
			})
			continue
		}
		if len(targetSet) > 0 && !targetSet[svc] {
			continue
		}
		ins, iErr := e.Adapter.InspectContainer(ctx, c.ID)
		oldDig := ""
		oldImgID := ""
		imgRef := c.Image
		if iErr == nil {
			oldDig = extractDigest(ins.RepoDigests)
			oldImgID = ins.ImageID
			if ins.Image != "" {
				imgRef = ins.Image
			}
		}
		baselines[svc] = svcBaseline{container: c, oldDigest: oldDig, oldImageID: oldImgID, imageRef: imgRef}
	}

	if len(baselines) == 0 {
		res.DurationMs = time.Since(started).Milliseconds()
		return res, nil
	}

	// 1. Pull target images explicitly unless hub already pushed them (SkipPull)
	if !req.SkipPull {
		for svc, base := range baselines {
			parsed, pErr := ParseImageRef(base.imageRef)
			var auth *runtime.RegistryAuth
			if pErr == nil {
				if rc := findCredentials(parsed.Registry, req.Credentials); rc != nil {
					auth = &runtime.RegistryAuth{Username: rc.Username, Password: rc.Password, Token: rc.Token}
				}
			}
			if pErr := e.Adapter.PullImage(ctx, base.imageRef, auth); pErr != nil {
				res.Outcomes = append(res.Outcomes, protocol.ServiceUpdateOutcome{
					ServiceName: svc,
					ImageRef:    base.imageRef,
					OldDigest:   base.oldDigest,
					Status:      "failed",
					Message:     fmt.Sprintf("pull image failed: %v", pErr),
				})
				res.DurationMs = time.Since(started).Milliseconds()
				return res, pErr
			}
		}
	}

	// 2. Deploy updated stack
	if _, err := e.Adapter.DeployStack(ctx, runtime.DeployStackRequest{
		StackName:    req.StackName,
		ComposeYAML:  req.ComposeYAML,
		OverrideYAML: req.OverrideYAML,
		EnvContent:   req.EnvContent,
		PullBeforeUp: !req.SkipPull,
	}); err != nil {
		// Immediate deploy failure -> attempt rollback if possible
		if req.AutoRollback {
			rbYAML, rbCount := buildRollbackCompose(req.ComposeYAML, func() map[string]string {
				m := make(map[string]string)
				for svc, base := range baselines {
					if base.oldDigest != "" {
						m[svc] = repoWithoutTag(base.imageRef) + "@" + base.oldDigest
					} else if base.oldImageID != "" {
						m[svc] = base.oldImageID
					}
				}
				return m
			}())
			if rbCount > 0 {
				_, _ = e.Adapter.DeployStack(ctx, runtime.DeployStackRequest{
					StackName:    req.StackName,
					ComposeYAML:  rbYAML,
					OverrideYAML: req.OverrideYAML,
					EnvContent:   req.EnvContent,
					PullBeforeUp: false,
				})
			}
		}
		for svc, base := range baselines {
			st := "failed"
			if req.AutoRollback && (base.oldDigest != "" || base.oldImageID != "") {
				st = "rolled_back"
			}
			oldID := base.oldDigest
			if oldID == "" {
				oldID = base.oldImageID
			}
			res.Outcomes = append(res.Outcomes, protocol.ServiceUpdateOutcome{
				ServiceName: svc,
				ImageRef:    base.imageRef,
				OldDigest:   oldID,
				Status:      st,
				Message:     err.Error(),
			})
		}
		res.DurationMs = time.Since(started).Milliseconds()
		return res, nil
	}

	// 3. Wait for running + healthcheck verification
	timeoutSec := req.HealthcheckTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 120
	}
	healthDeadline := time.Now().Add(time.Duration(timeoutSec) * time.Second)

	rollbackImages := make(map[string]string)
	for svc, base := range baselines {
		healthy, newDigest, newImageID, reason := e.waitForServiceHealthy(ctx, req.StackName, svc, healthDeadline)
		oldRefDigest := base.oldDigest
		if oldRefDigest == "" {
			oldRefDigest = base.oldImageID
		}
		newRefDigest := newDigest
		if newRefDigest == "" {
			newRefDigest = newImageID
		}
		if healthy {
			status := "updated"
			if base.oldDigest != "" && newDigest != "" && base.oldDigest == newDigest {
				status = "up_to_date"
			} else if base.oldDigest == "" && base.oldImageID != "" && newImageID != "" && base.oldImageID == newImageID {
				status = "up_to_date"
			}
			res.Outcomes = append(res.Outcomes, protocol.ServiceUpdateOutcome{
				ServiceName: svc,
				ImageRef:    base.imageRef,
				OldDigest:   oldRefDigest,
				NewDigest:   newRefDigest,
				Status:      status,
			})
			continue
		}

		e.Logger.Warn("updated container failed healthcheck", "stack", req.StackName, "service", svc, "reason", reason)
		if req.AutoRollback && (base.oldDigest != "" || base.oldImageID != "") {
			if base.oldDigest != "" {
				rollbackImages[svc] = repoWithoutTag(base.imageRef) + "@" + base.oldDigest
			} else {
				rollbackImages[svc] = base.oldImageID
			}
			res.Outcomes = append(res.Outcomes, protocol.ServiceUpdateOutcome{
				ServiceName: svc,
				ImageRef:    base.imageRef,
				OldDigest:   oldRefDigest,
				NewDigest:   newRefDigest,
				Status:      "rolled_back",
				Message:     reason,
			})
		} else {
			res.Outcomes = append(res.Outcomes, protocol.ServiceUpdateOutcome{
				ServiceName: svc,
				ImageRef:    base.imageRef,
				OldDigest:   oldRefDigest,
				NewDigest:   newRefDigest,
				Status:      "failed",
				Message:     reason,
			})
		}
	}

	// 4. Execute rollback deploy for any failed service while keeping hub compose.yaml intact
	if len(rollbackImages) > 0 {
		rbYAML, rbCount := buildRollbackCompose(req.ComposeYAML, rollbackImages)
		if rbCount > 0 {
			if _, rbErr := e.Adapter.DeployStack(ctx, runtime.DeployStackRequest{
				StackName:    req.StackName,
				ComposeYAML:  rbYAML,
				OverrideYAML: req.OverrideYAML,
				EnvContent:   req.EnvContent,
				PullBeforeUp: false,
			}); rbErr != nil {
				for i := range res.Outcomes {
					if res.Outcomes[i].Status == "rolled_back" {
						res.Outcomes[i].Status = "failed"
						res.Outcomes[i].Message += "; rollback deploy failed: " + rbErr.Error()
					}
				}
			}
		}
	}

	res.DurationMs = time.Since(started).Milliseconds()
	return res, nil
}

func (e *Engine) waitForServiceHealthy(ctx context.Context, stackName, serviceName string, deadline time.Time) (healthy bool, newDigest string, newImageID string, reason string) {
	for {
		containers, err := e.Adapter.ListContainers(ctx, stackName)
		if err != nil {
			return false, "", "", fmt.Sprintf("list containers: %v", err)
		}
		var target *runtime.ContainerInfo
		for i := range containers {
			if serviceNameOf(containers[i]) == serviceName {
				target = &containers[i]
				break
			}
		}
		if target != nil {
			ins, iErr := e.Adapter.InspectContainer(ctx, target.ID)
			if iErr == nil {
				dig := extractDigest(ins.RepoDigests)
				imgID := ins.ImageID
				st := strings.ToLower(ins.State)
				hs := strings.ToLower(ins.HealthStatus)
				switch {
				case st == "exited" || st == "dead" || st == "restarting":
					return false, dig, imgID, fmt.Sprintf("container entered state %q", ins.State)
				case hs == "unhealthy":
					return false, dig, imgID, "container healthcheck reported unhealthy"
				case st == "running" && (hs == "healthy" || hs == "none" || hs == ""):
					return true, dig, imgID, ""
				}
			}
		}

		if time.Now().After(deadline) {
			return false, "", "", "healthcheck timeout exceeded"
		}
		select {
		case <-ctx.Done():
			return false, "", "", ctx.Err().Error()
		case <-time.After(e.HealthPollInterval):
		}
	}
}

func buildRollbackCompose(composeYAML string, pinnedImages map[string]string) (string, int) {
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(composeYAML), &doc); err != nil {
		return composeYAML, 0
	}
	svcs, ok := doc["services"].(map[string]any)
	if !ok {
		return composeYAML, 0
	}
	changed := 0
	for svcName, img := range pinnedImages {
		if rawSvc, exists := svcs[svcName]; exists {
			if svcMap, ok := rawSvc.(map[string]any); ok {
				svcMap["image"] = img
				changed++
			}
		}
	}
	if changed == 0 {
		return composeYAML, 0
	}
	out, err := yaml.Marshal(doc)
	if err != nil {
		return composeYAML, 0
	}
	return string(out), changed
}

func extractDigest(repoDigests []string) string {
	for _, rd := range repoDigests {
		if idx := strings.IndexByte(rd, '@'); idx >= 0 {
			return strings.TrimSpace(rd[idx+1:])
		}
		if strings.HasPrefix(rd, "sha256:") {
			return strings.TrimSpace(rd)
		}
	}
	return ""
}

func repoWithoutTag(ref string) string {
	if at := strings.IndexByte(ref, '@'); at >= 0 {
		ref = ref[:at]
	}
	lastSlash := strings.LastIndexByte(ref, '/')
	lastColon := strings.LastIndexByte(ref, ':')
	if lastColon > lastSlash {
		return ref[:lastColon]
	}
	return ref
}

func serviceNameOf(c runtime.ContainerInfo) string {
	if strings.TrimSpace(c.Service) != "" {
		return c.Service
	}
	return c.Name
}

func toSet(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		if t := strings.TrimSpace(it); t != "" {
			m[t] = true
		}
	}
	return m
}

func findCredentials(registry string, list []protocol.RegistryCredentials) *protocol.RegistryCredentials {
	for i := range list {
		if strings.EqualFold(strings.TrimSpace(list[i].Registry), registry) {
			return &list[i]
		}
	}
	return nil
}
