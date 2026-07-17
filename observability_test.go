package otelkit

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
)

func TestSetupDisabled(t *testing.T) {
	shutdown, err := Setup(context.Background(), Config{Enabled: false})
	if err != nil {
		t.Fatalf("Setup returned error: %v", err)
	}
	if shutdown == nil {
		t.Fatal("expected shutdown function")
	}
	if err := shutdown(); err != nil {
		t.Fatalf("shutdown returned error: %v", err)
	}
}

func TestSetupRequiresServiceNameWhenEnabled(t *testing.T) {
	_, err := Setup(context.Background(), Config{Enabled: true, Endpoint: "localhost:4318"})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "service name") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestSetupRequiresEndpointWhenEnabled(t *testing.T) {
	_, err := Setup(context.Background(), Config{Enabled: true, ServiceName: "test-service"})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "endpoint") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestNormalizeOTLPProtocol(t *testing.T) {
	tests := []struct {
		name     string
		protocol OTLPProtocol
		want     OTLPProtocol
	}{
		{name: "default", want: OTLPProtocolGRPC},
		{name: "grpc", protocol: OTLPProtocolGRPC, want: OTLPProtocolGRPC},
		{name: "http protobuf", protocol: OTLPProtocolHTTPProtobuf, want: OTLPProtocolHTTPProtobuf},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := normalizeOTLPProtocol(tt.protocol)
			if err != nil {
				t.Fatalf("normalizeOTLPProtocol returned error: %v", err)
			}
			if got != tt.want {
				t.Fatalf("normalizeOTLPProtocol() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSetupRejectsInvalidOTLPProtocol(t *testing.T) {
	_, err := Setup(context.Background(), Config{
		Enabled:     true,
		ServiceName: "test-service",
		Endpoint:    "localhost:4317",
		Protocol:    "invalid",
	})
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "unsupported OTLP protocol") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestDefaultDuration(t *testing.T) {
	fallback := 10 * time.Second
	if got := defaultDuration(0, fallback); got != fallback {
		t.Fatalf("expected fallback, got %v", got)
	}
	if got := defaultDuration(time.Second, fallback); got != time.Second {
		t.Fatalf("expected explicit value, got %v", got)
	}
}

func TestHTTPClientSpanNameFormatter(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://api.example.com/users/123", nil)
	if err != nil {
		t.Fatal(err)
	}

	got := httpClientSpanNameFormatter("", req)
	want := "GET api.example.com"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestTraceFuncReturnsError(t *testing.T) {
	want := errors.New("boom")
	err := TraceFunc(context.Background(), "test", "operation", func(context.Context) error {
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func TestAttributeHelpers(t *testing.T) {
	cases := map[attribute.Key]attribute.Key{
		TenantID("tenant-1").Key:       "tenant.id",
		EntityID("invoice", "123").Key: "invoice.id",
		ExternalSystem("provider").Key: "external.system",
		Operation("sync").Key:          "operation.name",
		QueueName("jobs").Key:          "queue.name",
		RetryAttempt(2).Key:            "retry.attempt",
	}

	for got, want := range cases {
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
}
