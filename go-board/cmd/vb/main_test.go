package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCLIEndToEnd(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "vb")
	build := exec.Command("go", "build", "-o", binary, ".")
	if output, err := build.CombinedOutput(); err != nil { t.Fatalf("build vb: %v\n%s", err, output) }

	root := t.TempDir()
	boardDir := filepath.Join(root, "board")
	claimsFile := filepath.Join(root, "claims.json")
	port := freePort(t)
	server := exec.Command(binary, "serve", "--dir", boardDir, "--port", fmt.Sprint(port), "--no-inspect")
	server.Env = append(os.Environ(), "BOARD_USER=vb-e2e")
	stdout, err := server.StdoutPipe()
	if err != nil { t.Fatal(err) }
	server.Stderr = io.Discard
	if err := server.Start(); err != nil { t.Fatal(err) }
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	lines := make(chan string, 8)
	go func() { scanner := bufio.NewScanner(stdout); for scanner.Scan() { lines <- scanner.Text() }; close(lines) }()
	select {
	case line := <-lines:
		if !strings.HasPrefix(line, "board  http://127.0.0.1:") { t.Fatalf("unexpected serve output %q", line) }
	case <-time.After(5*time.Second): t.Fatal("serve did not start")
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	waitForHTTP(t, base)
	env := append(os.Environ(), "BOARD_URL="+base, "BOARD_PROFILE=e2e", "VB_CLAIMS_FILE="+claimsFile)

	t.Run("post", func(t *testing.T) {
		output := runCLI(t, env, binary, "post", "dev", "posted from vb")
		if !strings.HasPrefix(strings.TrimSpace(output), "#") { t.Fatalf("post output = %q", output) }
	})

	t.Run("wait", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		wait := exec.CommandContext(ctx, binary, "wait", "dev", "--timeout", "5s")
		wait.Env = env
		var output, stderr bytes.Buffer
		wait.Stdout, wait.Stderr = &output, &stderr
		if err := wait.Start(); err != nil { t.Fatal(err) }
		time.Sleep(300*time.Millisecond)
		_ = runCLI(t, env, binary, "post", "dev", "arrived after wait")
		if err := wait.Wait(); err != nil { t.Fatalf("wait: %v; stdout=%s stderr=%s", err, output.String(), stderr.String()) }
		if !strings.Contains(output.String(), "arrived after wait") { t.Fatalf("wait output = %q", output.String()) }
	})

	t.Run("tasks", func(t *testing.T) {
		created := runCLI(t, env, binary, "tasks", "create", "work", "finish this task")
		id := strings.TrimPrefix(strings.TrimSpace(created), "#")
		if id == "" { t.Fatalf("create output = %q", created) }
		claimed := runCLI(t, env, binary, "tasks", "claim", id)
		if !strings.Contains(claimed, "claimed #"+id) { t.Fatalf("claim output = %q", claimed) }
		completed := runCLI(t, env, binary, "tasks", "complete", id, "finished")
		if !strings.Contains(completed, "completed #"+id) { t.Fatalf("complete output = %q", completed) }
	})
}

func runCLI(t *testing.T, env []string, binary string, args ...string) string {
	t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Env = env
	output, err := cmd.CombinedOutput()
	if err != nil { t.Fatalf("vb %s: %v\n%s", strings.Join(args," "), err, output) }
	return string(output)
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil { t.Fatal(err) }
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func waitForHTTP(t *testing.T, base string) {
	t.Helper()
	deadline := time.Now().Add(5*time.Second)
	for time.Now().Before(deadline) {
		response, err := http.Get(base + "/")
		if err == nil { response.Body.Close(); if response.StatusCode < 500 { return } }
		time.Sleep(25*time.Millisecond)
	}
	t.Fatalf("board at %s did not become ready", base)
}
