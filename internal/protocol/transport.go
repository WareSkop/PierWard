package protocol

import (
	"context"
	"errors"
	"io"
	"sync"

	"github.com/gorilla/websocket"
)

var ErrTransportClosed = errors.New("transport closed")

// Transport abstracts bidirectional Envelope exchange (WebSocket or in-memory pipe).
type Transport interface {
	Send(ctx context.Context, env Envelope) error
	Receive(ctx context.Context) (Envelope, error)
	Close() error
}

// PipeTransport implements an in-memory bidirectional Transport pair for standalone mode and tests.
type PipeTransport struct {
	in     <-chan Envelope
	out    chan<- Envelope
	done   chan struct{}
	once   sync.Once
	peerFn func()
}

// NewPipePair creates two connected in-memory Transports.
func NewPipePair(bufSize int) (Transport, Transport) {
	if bufSize <= 0 {
		bufSize = 64
	}
	aToB := make(chan Envelope, bufSize)
	bToA := make(chan Envelope, bufSize)
	doneA := make(chan struct{})
	doneB := make(chan struct{})

	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			close(doneA)
			close(doneB)
		})
	}

	a := &PipeTransport{in: bToA, out: aToB, done: doneA, peerFn: closeBoth}
	b := &PipeTransport{in: aToB, out: bToA, done: doneB, peerFn: closeBoth}
	return a, b
}

func (p *PipeTransport) Send(ctx context.Context, env Envelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	select {
	case <-p.done:
		return ErrTransportClosed
	case <-ctx.Done():
		return ctx.Err()
	case p.out <- env:
		return nil
	}
}

func (p *PipeTransport) Receive(ctx context.Context) (Envelope, error) {
	select {
	case <-p.done:
		return Envelope{}, ErrTransportClosed
	case <-ctx.Done():
		return Envelope{}, ctx.Err()
	case env, ok := <-p.in:
		if !ok {
			return Envelope{}, ErrTransportClosed
		}
		return env, nil
	}
}

func (p *PipeTransport) Close() error {
	p.once.Do(func() {
		if p.peerFn != nil {
			p.peerFn()
		}
	})
	return nil
}

// WSTransport implements Transport over a Gorilla WebSocket connection.
type WSTransport struct {
	conn    *websocket.Conn
	writeMu sync.Mutex
	closeMu sync.Once
}

const defaultWSReadLimit = 8 << 20 // 8 MiB max frame size (comfortably fits 256-512 KiB Base64 chunks)

func NewWSTransport(conn *websocket.Conn) *WSTransport {
	if conn != nil {
		conn.SetReadLimit(defaultWSReadLimit)
	}
	return &WSTransport{conn: conn}
}

func (w *WSTransport) Send(_ context.Context, env Envelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	if err := w.conn.WriteJSON(env); err != nil {
		return err
	}
	return nil
}

func (w *WSTransport) Receive(_ context.Context) (Envelope, error) {
	var env Envelope
	if err := w.conn.ReadJSON(&env); err != nil {
		if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) || errors.Is(err, io.EOF) {
			return Envelope{}, ErrTransportClosed
		}
		return Envelope{}, err
	}
	if err := env.Validate(); err != nil {
		return Envelope{}, err
	}
	return env, nil
}

func (w *WSTransport) Close() error {
	var err error
	w.closeMu.Do(func() {
		w.writeMu.Lock()
		_ = w.conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
		w.writeMu.Unlock()
		err = w.conn.Close()
	})
	return err
}
