package protocol

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"
)

func TestEnvelopeValidateAndRoundtrip(t *testing.T) {
	env, err := NewEnvelope("agent-1", "hub", TypeStackDeploy, StackDeployPayload{
		StackName:   "caddy",
		ComposeYAML: "services: {}",
	})
	if err != nil {
		t.Fatalf("NewEnvelope failed: %v", err)
	}
	if err := env.Validate(); err != nil {
		t.Fatalf("Validate failed: %v", err)
	}

	b, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}

	var decoded Envelope
	if err := json.Unmarshal(b, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	var payload StackDeployPayload
	if err := DecodePayload(decoded, &payload); err != nil {
		t.Fatalf("DecodePayload failed: %v", err)
	}
	if payload.StackName != "caddy" {
		t.Fatalf("expected stack_name=caddy, got %q", payload.StackName)
	}

	env.HopCount = MaxHopCount + 1
	if err := env.Validate(); err == nil {
		t.Fatal("expected error for HopCount > MaxHopCount")
	}
}

func TestDispatcherParallelRPCAndStreams(t *testing.T) {
	hubTr, agentTr := NewPipePair(32)
	defer hubTr.Close()
	defer agentTr.Close()

	hubDisp := NewDispatcher("hub", hubTr)
	agentDisp := NewDispatcher("agent-1", agentTr)

	agentDisp.Handle(TypeHostPorts, func(_ context.Context, _ Envelope) (any, error) {
		return map[string]any{"ports": []int{80, 443}}, nil
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	go func() { _ = hubDisp.Run(ctx) }()
	go func() { _ = agentDisp.Run(ctx) }()

	// Parallel RPC calls
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var res struct {
				Ports []int `json:"ports"`
			}
			if err := hubDisp.CallRPC(ctx, "agent-1", TypeHostPorts, nil, &res); err != nil {
				t.Errorf("CallRPC failed: %v", err)
				return
			}
			if len(res.Ports) != 2 || res.Ports[0] != 80 {
				t.Errorf("unexpected ports: %+v", res.Ports)
			}
		}()
	}
	wg.Wait()

	// Stream multiplexing
	streamCh := make(chan Envelope, 4)
	hubDisp.OnStream("stream-42", streamCh)
	defer hubDisp.OffStream("stream-42")

	streamEnv, err := NewEnvelope("agent-1", "hub", TypeLogsStream, LogLinePayload{
		ContainerID: "c1",
		Stream:      "stdout",
		Timestamp:   time.Now().UTC(),
		Line:        "hello pierward",
	})
	if err != nil {
		t.Fatalf("NewEnvelope stream failed: %v", err)
	}
	streamEnv.StreamID = "stream-42"
	if err := agentDisp.Send(ctx, streamEnv); err != nil {
		t.Fatalf("Send stream failed: %v", err)
	}

	select {
	case got := <-streamCh:
		var line LogLinePayload
		if err := DecodePayload(got, &line); err != nil {
			t.Fatalf("DecodePayload stream failed: %v", err)
		}
		if line.Line != "hello pierward" {
			t.Fatalf("unexpected stream line: %q", line.Line)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for streamed envelope")
	}
}
