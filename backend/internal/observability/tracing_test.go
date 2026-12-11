package observability

import (
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/Mohith1612/qr-dining/internal/config"
	"github.com/rs/zerolog"
	"go.opentelemetry.io/otel"
	coltracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/grpc"
)

type fakeCollector struct {
	coltracepb.UnimplementedTraceServiceServer
	mu    sync.Mutex
	names []string
	svc   []string
}

func (c *fakeCollector) Export(_ context.Context, req *coltracepb.ExportTraceServiceRequest) (*coltracepb.ExportTraceServiceResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, rs := range req.GetResourceSpans() {
		for _, kv := range rs.GetResource().GetAttributes() {
			if kv.GetKey() == "service.name" {
				c.svc = append(c.svc, kv.GetValue().GetStringValue())
			}
		}
		for _, ss := range rs.GetScopeSpans() {
			for _, s := range ss.GetSpans() {
				c.names = append(c.names, s.GetName())
			}
		}
	}
	return &coltracepb.ExportTraceServiceResponse{}, nil
}

// TestSetupTracingExportsOverPlaintextGRPC pins the exporter configuration the
// deploy docs rely on: a bare host:port endpoint, plaintext gRPC, even when the
// standard OTLP endpoint variable carries an http:// scheme.
func TestSetupTracingExportsOverPlaintextGRPC(t *testing.T) {
	for _, env := range []string{"", "https://collector.invalid:4317"} {
		t.Run("env="+env, func(t *testing.T) { runExport(t, env) })
	}
}

func runExport(t *testing.T, env string) {
	if env != "" {
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", env)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	col := &fakeCollector{}
	srv := grpc.NewServer()
	coltracepb.RegisterTraceServiceServer(srv, col)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()

	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	t.Cleanup(func() { otel.SetTracerProvider(prevTP); otel.SetTextMapPropagator(prevProp) })

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shutdown, err := SetupTracing(ctx, config.OTelConfig{
		Enabled:           true,
		ExporterEndpoint:  lis.Addr().String(),
		ServiceName:       "tracing-test",
		TracesSampleRatio: 1,
	}, zerolog.Nop())
	if err != nil {
		t.Fatalf("SetupTracing: %v", err)
	}
	_, span := otel.Tracer("test").Start(ctx, "probe")
	span.End()
	if err := shutdown(ctx); err != nil {
		t.Fatalf("shutdown (flush) failed: %v", err)
	}
	col.mu.Lock()
	defer col.mu.Unlock()
	if len(col.names) != 1 || col.names[0] != "probe" {
		t.Fatalf("collector got spans %v, want [probe]", col.names)
	}
	if len(col.svc) != 1 || col.svc[0] != "tracing-test" {
		t.Fatalf("collector got service.name %v, want [tracing-test]", col.svc)
	}
}

func TestSetupTracingDisabledIsNoop(t *testing.T) {
	prevTP := otel.GetTracerProvider()
	shutdown, err := SetupTracing(context.Background(), config.OTelConfig{Enabled: false}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	if otel.GetTracerProvider() != prevTP {
		t.Fatal("disabled tracing replaced the global tracer provider")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
}
