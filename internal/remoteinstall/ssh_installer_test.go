package remoteinstall

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
)

func TestShellQuoteAndNormalizeArch(t *testing.T) {
	if got := ShellQuote("hello'world"); got != `'hello'\''world'` {
		t.Fatalf("unexpected ShellQuote: %q", got)
	}
	cases := map[string]string{
		"x86_64":  "amd64",
		"aarch64": "arm64",
		"arm64":   "arm64",
		"armv7l":  "arm",
	}
	for in, want := range cases {
		got, err := NormalizeArch(in)
		if err != nil || got != want {
			t.Fatalf("NormalizeArch(%q) = (%q, %v), want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeArch("mips64"); err == nil {
		t.Fatal("expected error for unsupported arch")
	}
}

type mockSSHExec struct {
	mu          sync.Mutex
	cmds        []string
	loadedBytes []byte
}

func startMockSSHServer(t *testing.T, expectedUser, expectedPass string) (string, int, *mockSSHExec) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}

	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if c.User() == expectedUser && string(pass) == expectedPass {
				return &ssh.Permissions{}, nil
			}
			return nil, io.EOF
		},
	}
	cfg.AddHostKey(signer)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	rec := &mockSSHExec{}
	go func() {
		for {
			raw, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for newCh := range chans {
					if newCh.ChannelType() != "session" {
						_ = newCh.Reject(ssh.UnknownChannelType, "unsupported")
						continue
					}
					ch, chReqs, err := newCh.Accept()
					if err != nil {
						continue
					}
					go func(c ssh.Channel, rCh <-chan *ssh.Request) {
						defer c.Close()
						for req := range rCh {
							if req.Type != "exec" {
								_ = req.Reply(false, nil)
								continue
							}
							if len(req.Payload) < 4 {
								_ = req.Reply(false, nil)
								continue
							}
							n := binary.BigEndian.Uint32(req.Payload[:4])
							cmd := string(req.Payload[4 : 4+n])
							_ = req.Reply(true, nil)

							rec.mu.Lock()
							rec.cmds = append(rec.cmds, cmd)
							rec.mu.Unlock()

							var out string
							switch {
							case strings.Contains(cmd, "uname -m"):
								out = "aarch64\nodroid-test\n"
							case strings.Contains(cmd, "docker info"):
								out = "27.3.1\n"
							case strings.Contains(cmd, "docker ps -a"):
								out = ""
							case strings.Contains(cmd, "docker volume ls"):
								out = "pierward_agent_data\n"
							case strings.TrimSpace(cmd) == "docker load":
								data, _ := io.ReadAll(c)
								rec.mu.Lock()
								rec.loadedBytes = data
								rec.mu.Unlock()
								out = "Loaded image: ghcr.io/wareskop/pierward-agent:0.7.5\n"
							case strings.Contains(cmd, "docker run -d"):
								out = "abcdef1234567890\n"
							case strings.Contains(cmd, "docker inspect"):
								out = "running (exit=0)\n"
							case strings.Contains(cmd, "docker logs"):
								out = "level=WARN msg=\"dial hub ws: connection refused\"\n"
							}
							if out != "" {
								_, _ = io.WriteString(c, out)
							}
							exitPayload := make([]byte, 4)
							_, _ = c.SendRequest("exit-status", false, exitPayload)
							return
						}
					}(ch, chReqs)
				}
			}(raw)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port, rec
}

func TestInstallOverSSHStreamsTarAndStartsContainer(t *testing.T) {
	host, port, rec := startMockSSHServer(t, "ingo", "secret123")

	tarData := []byte("FAKE_DOCKER_TAR_STREAM_BYTES_FOR_ARM64")
	var gotOS, gotArch string

	res, err := InstallOverSSH(context.Background(), Request{
		Host:        host,
		Port:        port,
		Username:    "ingo",
		AuthMethod:  "password",
		Password:    "secret123",
		AgentID:     "agent-test99",
		StacksDir:   "/opt/pierward/stacks",
		HubURL:      "ws://192.168.1.49:8090/api/v1/agent/ws",
		EnrollToken: "enroll-tok-xyz",
		ImageRef:    "ghcr.io/wareskop/pierward-agent:0.7.5",
		WaitConnected: func(_ context.Context) bool {
			return true
		},
	}, func(_ context.Context, osName, arch string) (io.ReadCloser, error) {
		gotOS = osName
		gotArch = arch
		return io.NopCloser(bytes.NewReader(tarData)), nil
	})
	if err != nil {
		t.Fatalf("InstallOverSSH failed: %v", err)
	}
	if gotOS != "linux" || gotArch != "arm64" {
		t.Fatalf("expected linux/arm64 tar request, got %s/%s", gotOS, gotArch)
	}
	if res.AgentName != "odroid-test" || res.Arch != "arm64" || res.DockerVersion != "27.3.1" || res.ContainerID != "abcdef1234567890" || !res.Connected {
		t.Fatalf("unexpected result: %+v", res)
	}

	rec.mu.Lock()
	defer rec.mu.Unlock()
	if !bytes.Equal(rec.loadedBytes, tarData) {
		t.Fatalf("docker load received %q, want %q", string(rec.loadedBytes), string(tarData))
	}
	foundRun := false
	foundVolClean := false
	for _, c := range rec.cmds {
		if strings.Contains(c, "docker volume rm -f pierward_agent_data") {
			foundVolClean = true
		}
		if strings.Contains(c, "docker run -d") &&
			strings.Contains(c, "PIERWARD_HUB_URL=ws://192.168.1.49:8090/api/v1/agent/ws") &&
			strings.Contains(c, "PIERWARD_AGENT_NAME=odroid-test") &&
			strings.Contains(c, "ghcr.io/wareskop/pierward-agent:0.7.5") {
			foundRun = true
		}
	}
	if !foundVolClean {
		t.Fatalf("expected stale pierward_agent_data volume cleanup, cmds=%v", rec.cmds)
	}
	if !foundRun {
		t.Fatalf("expected docker run command with hub URL and image ref, cmds=%v", rec.cmds)
	}
}

func TestInstallOverSSHCapturesLogsWhenAgentDoesNotConnect(t *testing.T) {
	host, port, _ := startMockSSHServer(t, "ingo", "secret123")
	res, err := InstallOverSSH(context.Background(), Request{
		Host:           host,
		Port:           port,
		Username:       "ingo",
		AuthMethod:     "password",
		Password:       "secret123",
		AgentID:        "agent-unreach",
		StacksDir:      "/opt/pierward/stacks",
		HubURL:         "ws://192.168.1.49:8090/api/v1/agent/ws",
		EnrollToken:    "enroll-tok-xyz",
		ImageRef:       "ghcr.io/wareskop/pierward-agent:0.7.5",
		ConnectTimeout: 100 * time.Millisecond,
		WaitConnected: func(_ context.Context) bool {
			return false
		},
	}, func(_ context.Context, _, _ string) (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader([]byte("TAR"))), nil
	})
	if err != nil {
		t.Fatalf("InstallOverSSH failed: %v", err)
	}
	if res.Connected {
		t.Fatal("expected Connected=false when WaitConnected never succeeds")
	}
	if res.ContainerStatus != "running (exit=0)" {
		t.Fatalf("expected container status, got %q", res.ContainerStatus)
	}
	if !strings.Contains(res.ContainerLogs, "connection refused") {
		t.Fatalf("expected container logs diagnostic, got %q", res.ContainerLogs)
	}
}
