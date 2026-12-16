package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DimaGlobin/reservations/internal/store"
)

func TestConcurrentReservationConflict(t *testing.T) {
	ctx := context.Background()
	st, err := store.New(ctx, testPostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)

	srv := httptest.NewServer(newHandler(st))
	t.Cleanup(srv.Close)

	start := time.Now().UTC().Add(365 * 24 * time.Hour).Truncate(time.Second)
	end := start.Add(time.Hour)
	body, err := json.Marshal(map[string]any{
		"resource_id": 1,
		"start":       start,
		"end":         end,
		"customer":    "race-test",
	})
	if err != nil {
		t.Fatal(err)
	}

	const n = 2
	statuses := make([]int, n)
	errs := make([]error, n)
	startCh := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-startCh
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/reservations", bytes.NewReader(body))
			if err != nil {
				errs[i] = err
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				errs[i] = err
				return
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			statuses[i] = resp.StatusCode
		}(i)
	}
	close(startCh)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	var created, conflicts int
	for _, code := range statuses {
		switch code {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		}
	}
	if created != 1 || conflicts != 1 {
		t.Fatalf("want exactly one 201 and one 409, got statuses %v", statuses)
	}
}

func TestCreateReservationValidation(t *testing.T) {
	h := newHandler(nil)
	cases := []struct {
		name string
		body string
	}{
		{"end_before_start", `{"resource_id":1,"start":"2030-01-01T11:00:00Z","end":"2030-01-01T10:00:00Z","customer":"u"}`},
		{"end_equals_start", `{"resource_id":1,"start":"2030-01-01T10:00:00Z","end":"2030-01-01T10:00:00Z","customer":"u"}`},
		{"empty_customer", `{"resource_id":1,"start":"2030-01-01T10:00:00Z","end":"2030-01-01T11:00:00Z","customer":""}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/reservations", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
		})
	}
}

func testPostgresDSN(t *testing.T) string {
	t.Helper()
	if dsn := os.Getenv("TEST_DATABASE_URL"); dsn != "" {
		return dsn
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not found and TEST_DATABASE_URL is not set")
	}
	if err := exec.Command("docker", "image", "inspect", "postgres:16-alpine").Run(); err != nil {
		t.Skip("docker image postgres:16-alpine is not available and TEST_DATABASE_URL is not set")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	t.Cleanup(cancel)

	name := fmt.Sprintf("reservations-test-pg-%d-%d", os.Getpid(), time.Now().UnixNano())
	run := exec.CommandContext(ctx, "docker", "run", "-d", "--rm", "--pull=never",
		"--name", name,
		"-e", "POSTGRES_USER=reservations",
		"-e", "POSTGRES_PASSWORD=reservations",
		"-e", "POSTGRES_DB=reservations",
		"-p", "127.0.0.1::5432",
		"postgres:16-alpine",
	)
	if out, err := run.CombinedOutput(); err != nil {
		t.Skipf("cannot start postgres container: %v: %s", err, out)
	}
	t.Cleanup(func() {
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer rmCancel()
		_ = exec.CommandContext(rmCtx, "docker", "rm", "-f", name).Run()
	})

	portOut, err := exec.CommandContext(ctx, "docker", "port", name, "5432/tcp").Output()
	if err != nil {
		t.Fatalf("docker port: %v", err)
	}
	port, err := parseDockerPort(string(portOut))
	if err != nil {
		t.Fatalf("parse docker port %q: %v", portOut, err)
	}

	for {
		if exec.CommandContext(ctx, "docker", "exec", name,
			"pg_isready", "-q", "-h", "127.0.0.1", "-U", "reservations", "-d", "reservations").Run() == nil {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("postgres in docker did not become ready")
		case <-time.After(250 * time.Millisecond):
		}
	}

	schema, err := os.ReadFile(filepath.Join("..", "..", "db", "init.sql"))
	if err != nil {
		t.Fatal(err)
	}
	psql := exec.CommandContext(ctx, "docker", "exec", "-i", name,
		"psql", "-v", "ON_ERROR_STOP=1", "-U", "reservations", "-d", "reservations")
	psql.Stdin = bytes.NewReader(schema)
	if out, err := psql.CombinedOutput(); err != nil {
		t.Fatalf("apply init.sql: %v: %s", err, out)
	}

	return fmt.Sprintf("postgres://reservations:reservations@127.0.0.1:%d/reservations?sslmode=disable", port)
}

func parseDockerPort(out string) (int, error) {
	for line := range strings.SplitSeq(strings.TrimSpace(out), "\n") {
		i := strings.LastIndex(line, ":")
		if i < 0 {
			continue
		}
		port, err := strconv.Atoi(strings.TrimSpace(line[i+1:]))
		if err == nil {
			return port, nil
		}
	}
	return 0, fmt.Errorf("no port in output")
}
