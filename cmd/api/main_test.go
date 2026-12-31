package main

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"
)

func startTestServer(t *testing.T, handler http.Handler) (string, context.CancelFunc, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen test port: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	srv := newHTTPServer(handler, listener.Addr().String())
	go func() {
		done <- serveHTTP(ctx, srv, listener, time.Second)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	})
	return listener.Addr().String(), cancel, done
}

func waitServe(t *testing.T, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-time.After(2 * time.Second):
		t.Fatal("serveHTTP did not return within bound")
		return nil
	}
}

func TestServeHTTPStartsAndStopsCleanly(t *testing.T) {
	addr, cancel, done := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get("http://" + addr + "/healthz")
	if err != nil {
		t.Fatalf("GET running server: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK || string(body) != "ok" {
		t.Fatalf("response = status %d body %q err %v", response.StatusCode, body, err)
	}
	cancel()
	if err := waitServe(t, done); err != nil {
		t.Fatalf("clean shutdown returned error: %v", err)
	}
}

func TestServeHTTPWaitsForInFlightRequest(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	addr, cancel, done := startTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "finished")
	}))

	type responseResult struct {
		status int
		body   string
		err    error
	}
	responses := make(chan responseResult, 1)
	go func() {
		client := &http.Client{Timeout: 2 * time.Second}
		response, err := client.Get("http://" + addr + "/slow")
		if err != nil {
			responses <- responseResult{err: err}
			return
		}
		body, readErr := io.ReadAll(response.Body)
		_ = response.Body.Close()
		responses <- responseResult{status: response.StatusCode, body: string(body), err: readErr}
	}()

	<-started
	cancel()
	close(release)
	result := <-responses
	if result.err != nil || result.status != http.StatusOK || result.body != "finished" {
		t.Fatalf("in-flight response = %+v, want completed 200", result)
	}
	if err := waitServe(t, done); err != nil {
		t.Fatalf("graceful shutdown returned error: %v", err)
	}
}

func TestServeHTTPForcesCloseAfterShutdownTimeout(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(started)
		<-release
		_, _ = io.WriteString(w, "too late")
	}), listener.Addr().String())
	addr := listener.Addr().String()
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(ctx, srv, listener, 20*time.Millisecond)
	}()

	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		client := &http.Client{Timeout: 2 * time.Second}
		response, err := client.Get("http://" + addr + "/stuck")
		if err == nil {
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
	}()

	<-started
	cancel()
	err = waitServe(t, done)
	close(release)
	select {
	case <-requestDone:
	case <-time.After(2 * time.Second):
		t.Fatal("client request did not finish after forced close")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("blocked shutdown error = %v, want context.DeadlineExceeded", err)
	}
}

func TestServeHTTPReturnsStartupFailureWithoutWaitingForSignal(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer(http.NotFoundHandler(), listener.Addr().String())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(ctx, srv, listener, time.Second)
	}()
	err = waitServe(t, done)
	if err == nil || errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("closed-listener Serve error = %v, want real startup error", err)
	}
}

func TestListenHTTPRejectsOccupiedAddress(t *testing.T) {
	occupied, err := listenHTTP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	if listener, err := listenHTTP(occupied.Addr().String()); err == nil {
		_ = listener.Close()
		t.Fatalf("listenHTTP(%s) succeeded on occupied address", occupied.Addr())
	}
}

func TestServeHTTPTreatsErrServerClosedAsNormal(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}), listener.Addr().String())
	done := make(chan error, 1)
	go func() {
		done <- serveHTTP(context.Background(), srv, listener, time.Second)
	}()
	client := &http.Client{Timeout: time.Second}
	response, err := client.Get("http://" + listener.Addr().String() + "/")
	if err != nil {
		t.Fatalf("GET running server: %v", err)
	}
	_ = response.Body.Close()
	if err := srv.Close(); err != nil {
		t.Fatalf("close server: %v", err)
	}
	if err := waitServe(t, done); err != nil {
		t.Fatalf("serveHTTP() error = %v, want nil for ErrServerClosed", err)
	}
}
