package desktop

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"
)

type fakeWindow struct {
	show   func(string, string) error
	closed chan struct{}
	once   sync.Once
}

func (w *fakeWindow) Show(origin, token string) error { return w.show(origin, token) }
func (w *fakeWindow) Wait() error                     { <-w.closed; return nil }
func (w *fakeWindow) Quit()                           { w.once.Do(func() { close(w.closed) }) }

// When the window closes, Run cancels the server and waits for it to drain
// before it returns.
//
// 🔑 The proof reads the listener itself, and never dials its port again. An
// earlier version dialed the freed port and failed if the dial connected. On a
// host with a narrow ephemeral range another process takes that port within a
// second, so the dial reached a stranger's socket and the test failed for a
// reason outside desktop.Run (TKT-01M4YVD0RRE).
func TestOwnedListenerClosesWithWindow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	w := &fakeWindow{closed: make(chan struct{})}
	w.show = func(origin, token string) error {
		if token != "process-token" {
			t.Fatal("lost bootstrap token")
		}
		conn, err := net.Dial("tcp", origin)
		if err != nil {
			return err
		}
		conn.Close()
		w.Quit()
		return nil
	}
	var ln *net.TCPListener
	drained := make(chan struct{})
	err := Run(ctx, w, "process-token", func(ctx context.Context, ready func(string)) error {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return err
		}
		ln = l.(*net.TCPListener)
		// Deferred in this order, so the listener closes before drained does.
		defer close(drained)
		defer l.Close()
		ready(l.Addr().String())
		<-ctx.Done()
		// A real server takes time to drain. Without this pause, a Run that
		// forgot to wait could still pass, because the server raced it home.
		time.Sleep(50 * time.Millisecond)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	default:
		t.Fatal("Run returned before the server drained")
	}
	// The listener's own Accept proves it closed. It reads no port, so another
	// process that took the freed port cannot answer for it. The deadline makes
	// a listener that is still open fail at once, where Accept would block.
	_ = ln.SetDeadline(time.Now().Add(100 * time.Millisecond))
	if _, err := ln.Accept(); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("listener survived window closure: Accept returned %v, want net.ErrClosed", err)
	}
}

func TestStartupAndWindowFailuresDrainServer(t *testing.T) {
	for _, phase := range []string{"server", "window", "cancel-before-ready", "cancel-after-show", "server-after-show"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			failure := errors.New("startup failed")
			cleaned := make(chan struct{})
			shown := make(chan struct{})
			w := &fakeWindow{closed: make(chan struct{})}
			w.show = func(string, string) error {
				close(shown)
				if phase == "window" {
					return failure
				}
				if phase == "cancel-after-show" {
					cancel()
				}
				return nil
			}
			err := Run(ctx, w, "", func(ctx context.Context, ready func(string)) error {
				defer close(cleaned)
				if phase == "server" {
					return failure
				}
				if phase == "cancel-before-ready" {
					cancel()
					<-ctx.Done()
					return nil
				}
				ready("http://127.0.0.1:1")
				if phase == "server-after-show" {
					<-shown
					return failure
				}
				<-ctx.Done()
				return nil
			})
			select {
			case <-cleaned:
			default:
				t.Fatal("server cleanup incomplete")
			}
			if phase == "server" || phase == "window" || phase == "server-after-show" {
				if !errors.Is(err, failure) {
					t.Fatalf("got %v, want failure", err)
				}
			}
		})
	}
}
