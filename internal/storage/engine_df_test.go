package storage

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

// dockerStub serves an engine at API 1.57 whose /system/df answers with df.
func dockerStub(t *testing.T, df string) *engine.Client {
	t.Helper()
	dir, err := os.MkdirTemp("", "df")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "d.sock")
	listener, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	bodies := map[string]string{
		"/v1.57/images/json":     `[]`,
		"/v1.57/containers/json": `[]`,
		"/v1.57/volumes":         `{"Volumes":[{"Name":"data","Driver":"local","CreatedAt":"2025-01-01T00:00:00Z"}]}`,
		"/v1.57/system/df":       df,
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_ping" {
			w.Header().Set("Api-Version", "1.57")
			return
		}
		body, ok := bodies[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, body)
	})}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return engine.New(sock, time.Second)
}

// Cleanup decides what to delete from the engine's usage report, so both the
// current shape and an unreadable one are checked through the real client.
func TestCleanupPlanFromEngineDiskUsage(t *testing.T) {
	newService := func(df string) *Service {
		return NewService(ServiceConfig{Engine: dockerStub(t, df), Ops: stacks.NewOps(time.Minute, nil), Actions: &cleanupLog{}})
	}
	request := PlanRequest{Kind: "volumes", Selection: "unused"}

	s := newService(`{"ImageUsage":{},"ContainerUsage":{},"BuildCacheUsage":{},"VolumeUsage":{"TotalCount":1,"TotalSize":30,"Items":[{"Name":"data","UsageData":{"RefCount":0,"Size":30}}]}}`)
	p, err := s.CreatePlan(context.Background(), request)
	if err != nil || len(p.Items) != 1 || p.Items[0].Bytes == nil || *p.Items[0].Bytes != 30 {
		t.Fatalf("plan %+v error %v", p, err)
	}

	// Legacy fields from a 1.53+ engine are not a shape this client reads.
	s = newService(`{"Volumes":[{"Name":"data","UsageData":{"RefCount":0,"Size":30}}]}`)
	if p, err := s.CreatePlan(context.Background(), request); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("unrecognised usage produced plan %+v error %v", p, err)
	}
}
