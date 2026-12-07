package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	httpbackend "github.com/vercel/board/go-board/backend/http"
	"github.com/vercel/board/go-board/httpapi"
)

func inspect(o options, stdout, stderr io.Writer) int {
	base := o.get("url")
	if base == "" {
		base = os.Getenv("BOARD_URL")
	}
	if base == "" {
		return printFailure(stderr, o, 2, "no_board", "No board to inspect. Pass --url or set BOARD_URL.")
	}
	port := integer(o.get("port"), 4101)
	client, err := httpbackend.New(base, httpbackend.Options{
		Token:   os.Getenv("BOARD_TOKEN"),
		Profile: o.get("as"),
		As:      os.Getenv("BOARD_AS"),
	})
	if err != nil {
		return printFailure(stderr, o, 2, "invalid_url", err.Error())
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return printFailure(stderr, o, 1, "inspect_failed", err.Error())
	}
	defer listener.Close()

	address := listener.Addr().String()
	pageURL := "http://" + address
	handler := httpapi.Handler(client, httpapi.Options{
		Auth: httpapi.AuthOptions{AllowAnonymous: true},
	})
	server := &http.Server{
		Handler:           inspectHostGuard(address, handler),
		ReadHeaderTimeout: 5 * time.Second,
	}
	fmt.Fprintf(stdout, "inspector  %s\n", pageURL)
	if !o.has("no-open") {
		openBrowser(pageURL)
	}
	stopped := make(chan struct{})
	go func() {
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
		defer signal.Stop(signals)
		<-signals
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = server.Shutdown(ctx)
		close(stopped)
	}()
	err = server.Serve(listener)
	select {
	case <-stopped:
		return 0
	default:
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		return printFailure(stderr, o, 1, "inspect_failed", err.Error())
	}
	return 0
}

// hostOnlyGuard prevents DNS rebinding against a loopback board server.
func hostOnlyGuard(host string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "invalid host", http.StatusMisdirectedRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// The inspector acts as the CLI's identity, so it accepts requests only for its
// loopback host and only same-origin writes.
func inspectHostGuard(host string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != host {
			http.Error(w, "invalid host", http.StatusMisdirectedRequest)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Header.Get("Origin") != "http://"+host {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func openBrowser(raw string) {
	for _, command := range [][]string{
		{"open", raw},
		{"xdg-open", raw},
		{"rundll32", "url.dll,FileProtocolHandler", raw},
	} {
		if _, err := exec.LookPath(command[0]); err != nil {
			continue
		}
		cmd := exec.Command(command[0], command[1:]...)
		_ = cmd.Start()
		return
	}
}
