//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
)

type harness struct {
	t               *testing.T
	container       testcontainers.Container
	server          *exec.Cmd
	serverURL       string
	assistantBinary string
	serverBinary    string
	credentialsPath string
	uploadStatePath string
	dsn             string
	directory       string
	environment     []string
	logs            lockedBuffer
	stopped         bool
}

func newHarness(t *testing.T) *harness {
	return newHarnessWithEnv(t)
}

func newHarnessWithEnv(t *testing.T, environment ...string) *harness {
	t.Helper()
	if testing.Short() {
		t.Skip("skipping E2E harness in short mode")
	}
	for _, binary := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s is unavailable", binary)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	container, err := tcpostgres.Run(ctx,
		"postgres:16-alpine",
		tcpostgres.WithDatabase("assistant"),
		tcpostgres.WithUsername("assistant"),
		tcpostgres.WithPassword("test-password"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		t.Fatalf("start PostgreSQL container: %v", err)
	}
	h := &harness{t: t, container: container, environment: environment}
	t.Cleanup(func() {
		h.stopServer()
		if err := testcontainers.TerminateContainer(container); err != nil {
			t.Errorf("terminate PostgreSQL container: %v", err)
		}
	})
	h.dsn, err = container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("container connection string: %v", err)
	}
	h.directory = t.TempDir()
	projectRoot, err := filepath.Abs("../..")
	if err != nil {
		t.Fatalf("resolve project root: %v", err)
	}
	h.serverBinary = filepath.Join(h.directory, "server")
	runCommand(t, projectRoot, nil, "go", "build", "-o", h.serverBinary, "./cmd/server")
	h.assistantBinary = filepath.Join(h.directory, "assistant")
	runCommand(t, projectRoot, nil, "go", "build", "-o", h.assistantBinary, "./cmd/assistant")
	h.credentialsPath = filepath.Join(h.directory, "credentials.json")
	h.uploadStatePath = filepath.Join(h.directory, "upload.json")
	h.startServer()
	return h
}

func (h *harness) startServer() {
	h.t.Helper()
	address := freeAddress(h.t)
	h.serverURL = "http://" + address
	h.server = exec.Command(h.serverBinary)
	h.server.Dir = h.directory
	h.server.Env = append(os.Environ(),
		"DATABASE_DSN="+h.dsn,
		"STORAGE_DIR="+filepath.Join(h.directory, "data"),
		"HTTP_ADDRESS="+address,
		"HTTP_SHUTDOWN_TIMEOUT=5s",
		"LOG_LEVEL=error",
		"ARGON2_MEMORY_KIB=1024",
		"ARGON2_ITERATIONS=1",
		"WORKER_COUNT=2",
		"PROCESSING_LEASE=2s",
		"DISPATCHER_POLL_INTERVAL=10ms",
		"HEARTBEAT_INTERVAL=50ms",
		"UPLOAD_TTL=1h",
		"UPLOAD_PART_SIZE_BYTES=2097152",
		"MAX_FILE_SIZE_BYTES=209715200",
		"SPEECH_PROVIDER=mock",
		"LLM_PROVIDER=mock",
		"SPEECH_SCENARIO=success",
		"LLM_SCENARIO=success",
	)
	h.server.Env = append(h.server.Env, h.environment...)
	h.server.Stdout = &h.logs
	h.server.Stderr = &h.logs
	h.stopped = false
	if err := h.server.Start(); err != nil {
		h.t.Fatalf("start server: %v", err)
	}
	h.waitForServer()
}

func (h *harness) waitForServer() {
	h.t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	client := &http.Client{Timeout: 200 * time.Millisecond}
	for time.Now().Before(deadline) {
		response, err := client.Get(h.serverURL + "/healthz")
		if err == nil {
			response.Body.Close()
			if response.StatusCode == http.StatusOK {
				return
			}
		}
		if h.server.ProcessState != nil {
			h.t.Fatalf("server exited before health check: %s", h.logs.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
	h.t.Fatalf("server did not become healthy: %s", h.logs.String())
}

func (h *harness) killServer() {
	if h.stopped || h.server == nil || h.server.Process == nil {
		return
	}
	if err := h.server.Process.Kill(); err != nil {
		h.t.Errorf("kill server: %v", err)
	}
	_ = h.server.Wait()
	h.stopped = true
}

func (h *harness) stopServer() {
	if h.stopped || h.server == nil || h.server.Process == nil {
		return
	}
	h.stopped = true
	if err := h.server.Process.Signal(syscall.SIGTERM); err != nil && !strings.Contains(err.Error(), "process already finished") {
		h.t.Errorf("send SIGTERM: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- h.server.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			h.t.Errorf("server shutdown: %v; logs: %s", err, h.logs.String())
		}
	case <-time.After(10 * time.Second):
		_ = h.server.Process.Kill()
		<-done
		h.t.Errorf("server did not stop gracefully: %s", h.logs.String())
	}
}

func (h *harness) runCLI(password string, args ...string) (string, error) {
	command := h.cliCommand(args...)
	if password != "" {
		command.Stdin = strings.NewReader(password + "\n")
	}
	output, err := command.CombinedOutput()
	return string(output), err
}

func (h *harness) startCLI(args ...string) (*exec.Cmd, *lockedBuffer) {
	command := h.cliCommand(args...)
	logs := &lockedBuffer{}
	command.Stdout = logs
	command.Stderr = logs
	if err := command.Start(); err != nil {
		h.t.Fatalf("start CLI: %v", err)
	}
	return command, logs
}

func (h *harness) cliCommand(args ...string) *exec.Cmd {
	command := exec.Command(h.assistantBinary, args...)
	command.Env = append(os.Environ(),
		"ASSISTANT_API_URL="+h.serverURL,
		"ASSISTANT_CREDENTIALS_FILE="+h.credentialsPath,
		"ASSISTANT_UPLOAD_STATE_FILE="+h.uploadStatePath,
	)
	return command
}

func runCommand(t *testing.T, directory string, environment []string, name string, args ...string) {
	t.Helper()
	command := exec.Command(name, args...)
	command.Dir = directory
	command.Env = append(os.Environ(), environment...)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v: %s", name, args, err, output)
	}
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate HTTP address: %v", err)
	}
	defer listener.Close()
	return listener.Addr().String()
}

type lockedBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}
