package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
)

const (
	ProtocolVersion = 1
	MaxHopCount     = 4
)

type Encoding string

const (
	EncodingJSON     Encoding = "json"
	EncodingZstdJSON Encoding = "zstd+json"
)

// Envelope is the unified routing-capable message wrapper between Hub, Proxy-Agent, and Agent.
type Envelope struct {
	Version       int             `json:"version"`
	ID            string          `json:"id"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	StreamID      string          `json:"stream_id,omitempty"`
	SourceID      string          `json:"source_id"`
	TargetID      string          `json:"target_id"`
	HopCount      int             `json:"hop_count"`
	Timestamp     time.Time       `json:"timestamp"`
	Type          string          `json:"type"`
	Encoding      Encoding        `json:"encoding"`
	Payload       json.RawMessage `json:"payload"`
}

// NewEnvelope creates a validated Envelope with a fresh UUIDv7 and JSON-encoded payload.
func NewEnvelope(sourceID, targetID, msgType string, payload any) (Envelope, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Envelope{}, fmt.Errorf("generate envelope id: %w", err)
	}
	raw, err := marshalPayload(payload)
	if err != nil {
		return Envelope{}, err
	}
	return Envelope{
		Version:   ProtocolVersion,
		ID:        id.String(),
		SourceID:  sourceID,
		TargetID:  targetID,
		HopCount:  0,
		Timestamp: time.Now().UTC(),
		Type:      msgType,
		Encoding:  EncodingJSON,
		Payload:   raw,
	}, nil
}

// NewReply creates a response Envelope linked via correlation_id to the incoming request.
func NewReply(req Envelope, sourceID, msgType string, payload any) (Envelope, error) {
	env, err := NewEnvelope(sourceID, req.SourceID, msgType, payload)
	if err != nil {
		return Envelope{}, err
	}
	env.CorrelationID = req.ID
	if req.StreamID != "" {
		env.StreamID = req.StreamID
	}
	return env, nil
}

// DecodePayload unmarshals the JSON payload of an Envelope into dst.
func DecodePayload(env Envelope, dst any) error {
	if dst == nil {
		return nil
	}
	if len(env.Payload) == 0 {
		return nil
	}
	if env.Encoding != "" && env.Encoding != EncodingJSON {
		return fmt.Errorf("unsupported envelope encoding %q", env.Encoding)
	}
	if err := json.Unmarshal(env.Payload, dst); err != nil {
		return fmt.Errorf("decode payload for %s: %w", env.Type, err)
	}
	return nil
}

// Validate checks required Envelope headers and hop limits.
func (e Envelope) Validate() error {
	if e.Version != ProtocolVersion {
		return fmt.Errorf("unsupported protocol version %d", e.Version)
	}
	if e.ID == "" {
		return errors.New("missing envelope id")
	}
	if e.SourceID == "" {
		return errors.New("missing source_id")
	}
	if e.TargetID == "" {
		return errors.New("missing target_id")
	}
	if e.HopCount < 0 || e.HopCount > MaxHopCount {
		return fmt.Errorf("hop_count %d out of bounds [0,%d]", e.HopCount, MaxHopCount)
	}
	if e.Type == "" {
		return errors.New("missing message type")
	}
	return nil
}

func marshalPayload(payload any) (json.RawMessage, error) {
	if payload == nil {
		return json.RawMessage(`{}`), nil
	}
	if raw, ok := payload.(json.RawMessage); ok {
		return raw, nil
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal payload: %w", err)
	}
	return json.RawMessage(b), nil
}
