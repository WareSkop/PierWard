package protocol

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
)

type HandlerFunc func(ctx context.Context, req Envelope) (any, error)

// Dispatcher multiplexes RPC calls, incoming request handlers, and stream channels over a Transport.
type Dispatcher struct {
	localID   string
	transport Transport

	mu       sync.RWMutex
	handlers map[string]HandlerFunc
	pending  map[string]chan Envelope
	streams  map[string]chan<- Envelope
	closed   bool
}

func NewDispatcher(localID string, transport Transport) *Dispatcher {
	return &Dispatcher{
		localID:   localID,
		transport: transport,
		handlers:  make(map[string]HandlerFunc),
		pending:   make(map[string]chan Envelope),
		streams:   make(map[string]chan<- Envelope),
	}
}

func (d *Dispatcher) Handle(msgType string, fn HandlerFunc) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.handlers[msgType] = fn
}

func (d *Dispatcher) OnStream(streamID string, ch chan<- Envelope) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.streams[streamID] = ch
}

func (d *Dispatcher) OffStream(streamID string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.streams, streamID)
}

func (d *Dispatcher) Send(ctx context.Context, env Envelope) error {
	return d.transport.Send(ctx, env)
}

// Call sends an RPC Envelope and waits for its correlated response or context cancellation.
func (d *Dispatcher) Call(ctx context.Context, env Envelope) (Envelope, error) {
	ch := make(chan Envelope, 1)

	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return Envelope{}, ErrTransportClosed
	}
	d.pending[env.ID] = ch
	d.mu.Unlock()

	defer func() {
		d.mu.Lock()
		delete(d.pending, env.ID)
		d.mu.Unlock()
	}()

	if err := d.transport.Send(ctx, env); err != nil {
		return Envelope{}, err
	}

	select {
	case resp, ok := <-ch:
		if !ok {
			return Envelope{}, ErrTransportClosed
		}
		return resp, nil
	case <-ctx.Done():
		return Envelope{}, ctx.Err()
	}
}

// CallRPC is a convenience helper that sends an RPC payload and unmarshals RPCResult.Data into out.
func (d *Dispatcher) CallRPC(ctx context.Context, targetID, msgType string, payload any, out any) error {
	env, err := NewEnvelope(d.localID, targetID, msgType, payload)
	if err != nil {
		return err
	}
	resp, err := d.Call(ctx, env)
	if err != nil {
		return err
	}
	var res RPCResult
	if err := DecodePayload(resp, &res); err != nil {
		return err
	}
	if !res.Success {
		if res.Error != nil {
			return fmt.Errorf("%s: %s", res.Error.Code, res.Error.Message)
		}
		return errors.New("rpc failed")
	}
	if out != nil && len(res.Data) > 0 {
		if err := json.Unmarshal(res.Data, out); err != nil {
			return fmt.Errorf("decode rpc data: %w", err)
		}
	}
	return nil
}

// Run reads incoming Envelopes and dispatches them until ctx is canceled or transport closes.
func (d *Dispatcher) Run(ctx context.Context) error {
	defer d.closeAll()
	for {
		env, err := d.transport.Receive(ctx)
		if err != nil {
			return err
		}

		if env.CorrelationID != "" {
			d.mu.RLock()
			ch, ok := d.pending[env.CorrelationID]
			d.mu.RUnlock()
			if ok {
				select {
				case ch <- env:
				default:
				}
				continue
			}
		}

		if env.StreamID != "" {
			d.mu.RLock()
			streamCh, ok := d.streams[env.StreamID]
			d.mu.RUnlock()
			if ok {
				select {
				case streamCh <- env:
				default:
				}
				continue
			}
		}

		d.mu.RLock()
		handler, ok := d.handlers[env.Type]
		d.mu.RUnlock()
		if ok {
			go d.invokeHandler(ctx, env, handler)
		}
	}
}

func (d *Dispatcher) invokeHandler(ctx context.Context, req Envelope, fn HandlerFunc) {
	data, err := fn(ctx, req)
	var result RPCResult
	if err != nil {
		result = RPCResult{
			Success: false,
			Error: &ErrorInfo{
				Code:    "HANDLER_ERROR",
				Message: err.Error(),
			},
		}
	} else {
		var raw json.RawMessage
		if data != nil {
			b, mErr := json.Marshal(data)
			if mErr != nil {
				result = RPCResult{
					Success: false,
					Error:   &ErrorInfo{Code: "MARSHAL_ERROR", Message: mErr.Error()},
				}
			} else {
				raw = b
				result = RPCResult{Success: true, Data: raw}
			}
		} else {
			result = RPCResult{Success: true}
		}
	}

	reply, rErr := NewReply(req, d.localID, ResultType(req.Type), result)
	if rErr != nil {
		return
	}
	_ = d.transport.Send(ctx, reply)
}

func (d *Dispatcher) closeAll() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = true
	for id, ch := range d.pending {
		close(ch)
		delete(d.pending, id)
	}
}
