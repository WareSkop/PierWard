package remoteinstall

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/ssh"
)

// Request configures a remote pierward-agent installation over SSH.
type Request struct {
	Host                 string
	Port                 int
	Username             string
	AuthMethod           string // "password" | "key"
	Password             string
	PrivateKey           string
	PrivateKeyPassphrase string
	UseSudo              bool
	AgentID              string
	AgentName            string
	StacksDir            string
	ReplaceExisting      bool
	HubURL               string
	EnrollToken          string
	ImageRef             string
	// WaitConnected optionally polls until the newly started agent connects and registers in the Hub.
	WaitConnected func(ctx context.Context) bool
	// ConnectTimeout controls how long InstallOverSSH waits for connection / initial container stability.
	ConnectTimeout time.Duration
}

// Result describes the outcome of a remote SSH installation.
type Result struct {
	AgentID         string   `json:"agent_id"`
	AgentName       string   `json:"agent_name"`
	TargetHost      string   `json:"target_host"`
	Arch            string   `json:"arch"`
	DockerVersion   string   `json:"docker_version,omitempty"`
	ContainerID     string   `json:"container_id,omitempty"`
	Connected       bool     `json:"connected"`
	ContainerStatus string   `json:"container_status,omitempty"`
	ContainerLogs   string   `json:"container_logs,omitempty"`
	Steps           []string `json:"steps"`
}

// ImageTarProvider returns a Docker-loadable .tar stream for the requested target OS and architecture.
type ImageTarProvider func(ctx context.Context, osName, arch string) (io.ReadCloser, error)

// ShellQuote wraps s in POSIX single quotes so arbitrary values cannot trigger shell interpolation.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// NormalizeArch converts `uname -m` output into a Go/OCI architecture string.
func NormalizeArch(unameM string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(unameM)) {
	case "x86_64", "amd64":
		return "amd64", nil
	case "aarch64", "arm64":
		return "arm64", nil
	case "armv7l", "armv7", "armhf", "arm":
		return "arm", nil
	default:
		return "", fmt.Errorf("unsupported target architecture %q", strings.TrimSpace(unameM))
	}
}

func validateRequest(req *Request) error {
	req.Host = strings.TrimSpace(req.Host)
	if req.Host == "" || strings.ContainsAny(req.Host, " \t\r\n") {
		return errors.New("valid target host or IP is required")
	}
	if req.Port <= 0 {
		req.Port = 22
	}
	if req.Port > 65535 {
		return errors.New("SSH port must be between 1 and 65535")
	}
	req.Username = strings.TrimSpace(req.Username)
	if req.Username == "" {
		return errors.New("SSH username is required")
	}
	req.AuthMethod = strings.ToLower(strings.TrimSpace(req.AuthMethod))
	if req.AuthMethod == "" {
		if strings.TrimSpace(req.PrivateKey) != "" {
			req.AuthMethod = "key"
		} else {
			req.AuthMethod = "password"
		}
	}
	switch req.AuthMethod {
	case "password":
		if req.Password == "" {
			return errors.New("SSH password is required")
		}
	case "key":
		if strings.TrimSpace(req.PrivateKey) == "" {
			return errors.New("SSH private key is required")
		}
	default:
		return fmt.Errorf("unsupported SSH auth_method %q (expected password or key)", req.AuthMethod)
	}
	req.HubURL = strings.TrimSpace(req.HubURL)
	if req.HubURL == "" {
		return errors.New("hub_url is required")
	}
	req.AgentID = strings.TrimSpace(req.AgentID)
	if req.AgentID == "" {
		return errors.New("agent_id is required")
	}
	req.EnrollToken = strings.TrimSpace(req.EnrollToken)
	if req.EnrollToken == "" {
		return errors.New("enroll_token is required")
	}
	req.StacksDir = strings.TrimSpace(req.StacksDir)
	if req.StacksDir == "" {
		req.StacksDir = "/opt/pierward/stacks"
	}
	if !strings.HasPrefix(req.StacksDir, "/") || strings.ContainsAny(req.StacksDir, "\r\n\x00") {
		return errors.New("stacks_dir must be an absolute path without control characters")
	}
	return nil
}

func buildSSHAuth(req Request) ([]ssh.AuthMethod, error) {
	if req.AuthMethod == "key" {
		var (
			signer ssh.Signer
			err    error
		)
		if req.PrivateKeyPassphrase != "" {
			signer, err = ssh.ParsePrivateKeyWithPassphrase([]byte(req.PrivateKey), []byte(req.PrivateKeyPassphrase))
		} else {
			signer, err = ssh.ParsePrivateKey([]byte(req.PrivateKey))
		}
		if err != nil {
			return nil, fmt.Errorf("parse SSH private key: %w", err)
		}
		return []ssh.AuthMethod{ssh.PublicKeys(signer)}, nil
	}
	return []ssh.AuthMethod{
		ssh.Password(req.Password),
		ssh.KeyboardInteractive(func(_, _ string, questions []string, _ []bool) ([]string, error) {
			ans := make([]string, len(questions))
			for i := range questions {
				ans[i] = req.Password
			}
			return ans, nil
		}),
	}, nil
}

func runSSHCommand(ctx context.Context, client *ssh.Client, cmd string, stdin io.Reader) (string, string, error) {
	sess, err := client.NewSession()
	if err != nil {
		return "", "", fmt.Errorf("open SSH session: %w", err)
	}
	defer func() { _ = sess.Close() }()

	var stdout, stderr bytes.Buffer
	sess.Stdout = &stdout
	sess.Stderr = &stderr
	if stdin != nil {
		sess.Stdin = stdin
	}

	done := make(chan error, 1)
	go func() {
		done <- sess.Run(cmd)
	}()

	select {
	case <-ctx.Done():
		_ = sess.Signal(ssh.SIGKILL)
		_ = sess.Close()
		return stdout.String(), stderr.String(), ctx.Err()
	case err := <-done:
		return stdout.String(), stderr.String(), err
	}
}

func runPrivileged(ctx context.Context, client *ssh.Client, useSudo bool, password string, cmd string) (string, string, error) {
	if !useSudo {
		return runSSHCommand(ctx, client, cmd, nil)
	}
	if password != "" {
		return runSSHCommand(ctx, client, "sudo -S -p '' sh -c "+ShellQuote(cmd), strings.NewReader(password+"\n"))
	}
	return runSSHCommand(ctx, client, "sudo -n sh -c "+ShellQuote(cmd), nil)
}

func parseLoadedImageRef(stdout string) string {
	for _, line := range strings.Split(stdout, "\n") {
		line = strings.TrimSpace(line)
		if idx := strings.Index(strings.ToLower(line), "loaded image:"); idx >= 0 {
			ref := strings.TrimSpace(line[idx+len("loaded image:"):])
			if ref != "" {
				return ref
			}
		}
		if idx := strings.Index(strings.ToLower(line), "loaded image id:"); idx >= 0 {
			ref := strings.TrimSpace(line[idx+len("loaded image id:"):])
			if ref != "" {
				return ref
			}
		}
	}
	return ""
}

// InstallOverSSH connects to a remote Linux Docker host over SSH, streams the platform-matched
// pierward-agent image tar directly from tarProvider into `docker load`, and starts pierward-agent.
func InstallOverSSH(ctx context.Context, req Request, tarProvider ImageTarProvider) (Result, error) {
	var res Result
	if err := validateRequest(&req); err != nil {
		return res, err
	}
	if tarProvider == nil {
		return res, errors.New("image tar provider is required")
	}

	res.AgentID = req.AgentID
	res.TargetHost = req.Host

	authMethods, err := buildSSHAuth(req)
	if err != nil {
		return res, err
	}

	sshCfg := &ssh.ClientConfig{
		User:            req.Username,
		Auth:            authMethods,
		HostKeyCallback: ssh.InsecureIgnoreHostKey(),
		Timeout:         15 * time.Second,
	}

	addr := net.JoinHostPort(req.Host, strconv.Itoa(req.Port))
	dialer := &net.Dialer{Timeout: 15 * time.Second}
	rawConn, err := dialer.DialContext(ctx, "tcp", addr)
	if err != nil {
		return res, fmt.Errorf("SSH dial %s failed: %w", addr, err)
	}
	sshConn, chans, reqs, err := ssh.NewClientConn(rawConn, addr, sshCfg)
	if err != nil {
		_ = rawConn.Close()
		return res, fmt.Errorf("SSH handshake/authentication failed for %s@%s: %w", req.Username, addr, err)
	}
	client := ssh.NewClient(sshConn, chans, reqs)
	defer func() { _ = client.Close() }()
	res.Steps = append(res.Steps, fmt.Sprintf("Connected via SSH to %s@%s", req.Username, addr))

	// 1. Detect architecture & hostname.
	probeOut, probeErr, err := runSSHCommand(ctx, client, "uname -m && hostname", nil)
	if err != nil {
		return res, fmt.Errorf("detect target architecture/hostname failed: %w (%s)", err, strings.TrimSpace(probeErr))
	}
	lines := strings.Split(strings.TrimSpace(probeOut), "\n")
	if len(lines) == 0 {
		return res, errors.New("empty architecture output from target host")
	}
	arch, err := NormalizeArch(lines[0])
	if err != nil {
		return res, err
	}
	res.Arch = arch
	remoteHost := ""
	if len(lines) > 1 {
		remoteHost = strings.TrimSpace(lines[1])
	}
	agentName := strings.TrimSpace(req.AgentName)
	if agentName == "" {
		if remoteHost != "" {
			agentName = remoteHost
		} else {
			agentName = req.Host
		}
	}
	res.AgentName = agentName
	res.Steps = append(res.Steps, fmt.Sprintf("Detected target host %q (linux/%s)", agentName, arch))

	// 2. Verify Docker daemon availability.
	dockVer, dockErr, err := runPrivileged(ctx, client, req.UseSudo, req.Password, "docker info --format '{{.ServerVersion}}'")
	if err != nil {
		return res, fmt.Errorf("docker is not accessible on %s (try enabling sudo if needed): %w (%s)", req.Host, err, strings.TrimSpace(dockErr))
	}
	res.DockerVersion = strings.TrimSpace(dockVer)
	res.Steps = append(res.Steps, fmt.Sprintf("Verified Docker daemon v%s", res.DockerVersion))

	// 3. Check for existing pierward-agent container.
	existingOut, _, _ := runPrivileged(ctx, client, req.UseSudo, req.Password, "docker ps -a --filter 'name=^/pierward-agent$' --format '{{.ID}}'")
	if strings.TrimSpace(existingOut) != "" && !req.ReplaceExisting {
		return res, errors.New("container 'pierward-agent' already exists on target host; enable 'Replace existing agent' to reinstall")
	}

	// 4. Stream platform-matched pierward-agent image tar directly into `docker load` (zero internet on target).
	tarStream, err := tarProvider(ctx, "linux", arch)
	if err != nil {
		return res, fmt.Errorf("prepare pierward-agent image tar for linux/%s: %w", arch, err)
	}
	defer func() { _ = tarStream.Close() }()

	var loadOut, loadErr string
	if req.UseSudo && req.Password != "" {
		tmpTar := fmt.Sprintf("/tmp/pierward-agent-%s.tar", uuid.NewString()[:8])
		if _, wErr, err := runSSHCommand(ctx, client, "cat > "+ShellQuote(tmpTar), tarStream); err != nil {
			_, _, _ = runSSHCommand(ctx, client, "rm -f "+ShellQuote(tmpTar), nil)
			return res, fmt.Errorf("upload agent image tar to target host failed: %w (%s)", err, strings.TrimSpace(wErr))
		}
		loadOut, loadErr, err = runPrivileged(ctx, client, true, req.Password, "docker load -i "+ShellQuote(tmpTar))
		_, _, _ = runSSHCommand(ctx, client, "rm -f "+ShellQuote(tmpTar), nil)
		if err != nil {
			return res, fmt.Errorf("docker load failed on target host: %w (%s)", err, strings.TrimSpace(loadErr))
		}
	} else {
		loadCmd := "docker load"
		if req.UseSudo {
			loadCmd = "sudo -n docker load"
		}
		loadOut, loadErr, err = runSSHCommand(ctx, client, loadCmd, tarStream)
		if err != nil {
			return res, fmt.Errorf("docker load failed on target host: %w (%s)", err, strings.TrimSpace(loadErr))
		}
	}
	loadedRef := parseLoadedImageRef(loadOut)
	if loadedRef == "" {
		loadedRef = strings.TrimSpace(req.ImageRef)
	}
	if loadedRef == "" {
		return res, errors.New("docker load succeeded but did not report a loaded image reference")
	}
	res.Steps = append(res.Steps, fmt.Sprintf("Streamed and loaded image %s (no target internet required)", loadedRef))

	// 5. Ensure stacks directory exists and always clear stale state volume before fresh enrollment.
	if _, mErr, err := runPrivileged(ctx, client, req.UseSudo, req.Password, "mkdir -p "+ShellQuote(req.StacksDir)); err != nil {
		return res, fmt.Errorf("create stacks directory %s failed: %w (%s)", req.StacksDir, err, strings.TrimSpace(mErr))
	}
	if req.ReplaceExisting {
		_, _, _ = runPrivileged(ctx, client, req.UseSudo, req.Password, "docker rm -f pierward-agent >/dev/null 2>&1 || true")
		_, _, _ = runPrivileged(ctx, client, req.UseSudo, req.Password, "docker volume rm -f pierward_agent_data >/dev/null 2>&1 || true")
		res.Steps = append(res.Steps, "Removed previous pierward-agent container and state volume")
	} else {
		// Step 3 already verified no pierward-agent container exists; remove any orphaned state volume so
		// stale agent-state.json (old Hub URL / old token) cannot override the new enrollment credentials.
		staleVolOut, _, _ := runPrivileged(ctx, client, req.UseSudo, req.Password, "docker volume ls -q --filter 'name=^pierward_agent_data$'")
		if strings.TrimSpace(staleVolOut) != "" {
			_, _, _ = runPrivileged(ctx, client, req.UseSudo, req.Password, "docker volume rm -f pierward_agent_data >/dev/null 2>&1 || true")
			res.Steps = append(res.Steps, "Cleared stale pierward_agent_data state volume before enrollment")
		}
	}

	// 6. Start pierward-agent container.
	runCmd := strings.Join([]string{
		"docker run -d",
		"--name pierward-agent",
		"--restart unless-stopped",
		"--network host",
		"-v /var/run/docker.sock:/var/run/docker.sock",
		"-v pierward_agent_data:/data",
		"-v " + ShellQuote(req.StacksDir+":"+req.StacksDir),
		"-e " + ShellQuote("PIERWARD_HUB_URL="+req.HubURL),
		"-e " + ShellQuote("PIERWARD_AGENT_ID="+req.AgentID),
		"-e " + ShellQuote("PIERWARD_AGENT_NAME="+agentName),
		"-e " + ShellQuote("PIERWARD_ENROLL_TOKEN="+req.EnrollToken),
		"-e PIERWARD_DATA_DIR=/data",
		"-e " + ShellQuote("PIERWARD_STACKS_DIR="+req.StacksDir),
		ShellQuote(loadedRef),
	}, " ")

	cidOut, runErr, err := runPrivileged(ctx, client, req.UseSudo, req.Password, runCmd)
	if err != nil {
		return res, fmt.Errorf("start pierward-agent container failed: %w (%s)", err, strings.TrimSpace(runErr))
	}
	res.ContainerID = strings.TrimSpace(cidOut)
	res.Steps = append(res.Steps, fmt.Sprintf("Started pierward-agent container (%s)", res.ContainerID))

	// 7. Verify live registration or capture container status + logs for diagnostics.
	waitDur := req.ConnectTimeout
	if req.WaitConnected != nil {
		if waitDur <= 0 {
			waitDur = 15 * time.Second
		}
		deadline := time.Now().Add(waitDur)
		for {
			if req.WaitConnected(ctx) {
				res.Connected = true
				res.ContainerStatus = "running"
				res.Steps = append(res.Steps, "Verified agent connected and registered in Hub")
				return res, nil
			}
			if ctx.Err() != nil || !time.Now().Before(deadline) {
				break
			}
			select {
			case <-ctx.Done():
			case <-time.After(300 * time.Millisecond):
			}
		}
	} else if waitDur > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(waitDur):
		}
	}

	inspectOut, _, _ := runPrivileged(ctx, client, req.UseSudo, req.Password, "docker inspect -f '{{.State.Status}} (exit={{.State.ExitCode}})' pierward-agent 2>/dev/null || true")
	res.ContainerStatus = strings.TrimSpace(inspectOut)
	logsOut, logsErr, _ := runPrivileged(ctx, client, req.UseSudo, req.Password, "docker logs --tail 40 pierward-agent 2>&1 || true")
	combinedLogs := strings.TrimSpace(logsOut)
	if combinedLogs == "" {
		combinedLogs = strings.TrimSpace(logsErr)
	}
	if len(combinedLogs) > 4000 {
		combinedLogs = combinedLogs[len(combinedLogs)-4000:]
	}
	res.ContainerLogs = combinedLogs
	if req.WaitConnected != nil && !res.Connected {
		statusNote := res.ContainerStatus
		if statusNote == "" {
			statusNote = "unknown"
		}
		res.Steps = append(res.Steps, fmt.Sprintf("Agent did not register in Hub within %s (container status: %s)", waitDur.Round(time.Second), statusNote))
	}
	return res, nil
}
