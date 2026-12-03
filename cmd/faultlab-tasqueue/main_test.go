package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadWorkerMetrics(t *testing.T) {
	body := strings.Join([]string{
		"# HELP tasqueue_worker_attempts_total handler entries",
		"# TYPE tasqueue_worker_attempts_total counter",
		"tasqueue_worker_attempts_total 80",
		"# HELP tasqueue_worker_max_inflight_per_job deepest overlap",
		"# TYPE tasqueue_worker_max_inflight_per_job gauge",
		"tasqueue_worker_max_inflight_per_job 4",
		"# unrelated metric",
		"something_else 12",
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, body)
	}))
	defer srv.Close()

	peak, attempts, err := readWorkerMetrics(context.Background(), srv.URL)
	if err != nil {
		t.Fatalf("readWorkerMetrics: %v", err)
	}
	if peak != 4 || attempts != 80 {
		t.Fatalf("got peak=%d attempts=%d, want 4 and 80", peak, attempts)
	}
}

func TestReadWorkerMetricsRefusesAPartialBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "tasqueue_worker_attempts_total 80\n")
	}))
	defer srv.Close()

	if _, _, err := readWorkerMetrics(context.Background(), srv.URL); err == nil {
		t.Fatal("a body without the overlap gauge must be an error, not a zero")
	}
}

func TestReadWorkerMetricsRefusesAnUnreachableWorker(t *testing.T) {
	// A closed server: this is the shape of a driver whose Service name or port is wrong, and it must not be
	// reported as "no overlap observed".
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	url := srv.URL
	srv.Close()

	if _, _, err := readWorkerMetrics(context.Background(), url); err == nil {
		t.Fatal("an unreachable worker must be an error")
	}
}

func TestAtoi(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int
	}{
		{"0", 0}, {"4", 4}, {"80", 80}, {" 80 ", 80}, {"80\n", 80},
		{"", -1}, {"-1", -1}, {"4.0", -1}, {"abc", -1},
	} {
		if got := atoi(c.in); got != c.want {
			t.Errorf("atoi(%q) = %d, want %d", c.in, got, c.want)
		}
	}
}
