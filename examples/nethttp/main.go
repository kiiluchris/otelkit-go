package main

import (
	"context"
	"log"
	"net/http"
	"time"

	"github.com/kiiluchris/otelkit-go"
	"go.opentelemetry.io/otel/trace"
)

func main() {
	shutdown, err := otelkit.Setup(context.Background(), otelkit.Config{
		Enabled:               true,
		ServiceName:           "example-api",
		ServiceNamespace:      "examples",
		ServiceVersion:        "0.1.0",
		DeploymentEnvironment: "development",
		OTLP: otelkit.OTLPConfig{
			Endpoint: "localhost:4317",
			Protocol: otelkit.OTLPProtocolGRPC,
			Insecure: true,
		},
		TraceSampleRatio:      1.0,
		RuntimeMetricsEnabled: true,
		MetricExportInterval:  30 * time.Second,
	})
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		if err := shutdown(); err != nil {
			log.Printf("observability shutdown failed: %v", err)
		}
	}()

	mux := http.NewServeMux()
	mux.Handle("/health", otelkit.NewHTTPHandler("GET /health", http.HandlerFunc(healthHandler)))
	mux.Handle("/work", otelkit.NewHTTPHandler("GET /work", http.HandlerFunc(workHandler)))

	log.Println("listening on :8080")
	log.Fatal(http.ListenAndServe(":8080", mux))
}

func healthHandler(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok\n"))
}

func workHandler(w http.ResponseWriter, r *http.Request) {
	err := otelkit.TraceFunc(
		r.Context(),
		"example-api/work-handler",
		"DoWork",
		func(ctx context.Context) error {
			_, span := otelkit.StartSpan(
				ctx,
				"example-api/work-handler",
				"CallDependency",
				trace.WithAttributes(
					otelkit.ExternalSystem("example-dependency"),
					otelkit.Operation("fetch"),
				),
			)
			defer span.End()

			client := otelkit.NewHTTPClient(nil)
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com", nil)
			if err != nil {
				return err
			}

			resp, err := client.Do(req)
			if err != nil {
				return err
			}
			defer resp.Body.Close()

			return nil
		},
	)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("done\n"))
}
