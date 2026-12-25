package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDiskUsageKinds(t *testing.T) {
	for _, kind := range []DFKind{DFImages, DFContainers, DFVolumes, DFBuildCache} {
		t.Run(string(kind), func(t *testing.T) {
			var queries []string
			f := serveVer(t, "1.47", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				queries = append(queries, r.URL.RawQuery)
				body, err := os.ReadFile("testdata/system_df_" + string(kind) + ".json")
				if err != nil {
					t.Fatal(err)
				}
				w.Write(body)
			}))
			got, err := New(f.sock, time.Second).DiskUsage(ctx(t), kind)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got.Kinds, []DFKind{kind}) || !reflect.DeepEqual(queries, []string{"type=" + string(kind)}) {
				t.Fatalf("snapshot %+v queries %v", got, queries)
			}
			switch kind {
			case DFImages:
				if len(got.Images) != 2 || *got.Images[0].Size != 100 || *got.Images[0].SharedSize != 40 || got.Images[1].Size != nil {
					t.Fatalf("images %+v", got.Images)
				}
			case DFContainers:
				if len(got.Containers) != 1 || *got.Containers[0].SizeRw != 20 {
					t.Fatalf("containers %+v", got.Containers)
				}
			case DFVolumes:
				if len(got.Volumes) != 2 || got.Volumes[0].UsageData.Size != 30 || got.Volumes[0].UsageData.RefCount != 0 || got.Volumes[1].UsageData != nil {
					t.Fatalf("volumes %+v", got.Volumes)
				}
			case DFBuildCache:
				b := got.BuildCache[0]
				if b.ID != "cache" || b.Type != "regular" || b.Description != "RUN true" || *b.Size != 50 || !b.InUse || !b.Shared || b.UsageCount != 3 || b.LastUsedAt == nil || b.CreatedAt.IsZero() {
					t.Fatalf("cache %+v", b)
				}
			}
		})
	}
}
func TestDiskUsageFallback(t *testing.T) {
	for _, tc := range []struct {
		version string
		status  int
		want    []string
	}{{"1.44", 200, []string{""}}, {"1.47", 400, []string{"type=image", ""}}} {
		t.Run(tc.version, func(t *testing.T) {
			var queries []string
			f := serveVer(t, tc.version, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				queries = append(queries, r.URL.RawQuery)
				if r.URL.RawQuery != "" {
					w.WriteHeader(tc.status)
					return
				}
				body, _ := os.ReadFile("testdata/system_df_full.json")
				w.Write(body)
			}))
			got, err := New(f.sock, time.Second).DiskUsage(ctx(t), DFImages)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Kinds) != 4 || len(got.Images) != 2 || len(got.Containers) != 1 || len(got.Volumes) != 2 || len(got.BuildCache) != 1 || !reflect.DeepEqual(queries, tc.want) {
				t.Fatalf("snapshot %+v queries %v", got, queries)
			}
		})
	}
}
func TestDiskUsageInvalidAndError(t *testing.T) {
	c := New("", time.Second)
	if _, err := c.DiskUsage(context.Background(), DFKind("image&all=true")); err == nil || errors.Is(err, ErrUnavailable) {
		t.Fatalf("invalid kind: %v", err)
	}
	for _, status := range []int{400, 500} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			calls := 0
			c.version = "1.47"
			c.http = &http.Client{Transport: storageRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"message":"failure"}`))}, nil
			})}
			_, err := c.DiskUsage(context.Background(), DFVolumes)
			var action *ActionError
			if !errors.As(err, &action) || action.Status != status || calls != map[int]int{400: 2, 500: 1}[status] {
				t.Fatalf("calls %d error %v", calls, err)
			}
		})
	}
}
func TestBuildPruneCapability(t *testing.T) {
	for _, v := range []string{"1.47", "1.48", "1.49"} {
		c := New("", time.Second)
		c.version = v
		c.http = &http.Client{Transport: storageRoundTrip(func(*http.Request) (*http.Response, error) { t.Fatal("capability issued a request"); return nil, nil })}
		got, err := c.buildPruneByID(context.Background(), "1.48")
		if err != nil || got != (v != "1.47") {
			t.Fatalf("%s => %v %v", v, got, err)
		}
	}
	c := New("", time.Second)
	c.version = maxAPIVersion
	if got, err := c.BuildPruneByID(context.Background()); got || err != nil {
		t.Fatalf("capability must stay off: %v %v", got, err)
	}
}
func TestPruneBuildCache(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ids   []string
		bound time.Duration
	}{{"all", nil, 10 * time.Minute}, {"ids", []string{"a", "b"}, 10 * time.Minute}, {"caller", nil, time.Second}, {"empty", []string{}, 10 * time.Minute}} {
		t.Run(tc.name, func(t *testing.T) {
			c := New("", time.Millisecond)
			c.version = "1.47"
			calls := 0
			c.http = &http.Client{Transport: storageRoundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				if r.Method != "POST" || r.URL.Path != "/v1.47/build/prune" || r.URL.Query().Get("all") != "true" {
					t.Fatalf("request %s %s", r.Method, r.URL)
				}
				dl, ok := r.Context().Deadline()
				if !ok || time.Until(dl) > tc.bound || time.Until(dl) < tc.bound-time.Second/2 {
					t.Errorf("deadline %v", time.Until(dl))
				}
				filter := r.URL.Query().Get("filters")
				if tc.ids == nil && filter != "" {
					t.Errorf("unexpected filter %s", filter)
				}
				if len(tc.ids) > 0 {
					var got map[string][]string
					if json.Unmarshal([]byte(filter), &got) != nil || !reflect.DeepEqual(got, map[string][]string{"id": tc.ids}) {
						t.Errorf("filter %s", filter)
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"SpaceReclaimed":123}`))}, nil
			})}
			caller := context.Background()
			if tc.name == "caller" {
				var cancel context.CancelFunc
				caller, cancel = context.WithTimeout(caller, time.Second)
				defer cancel()
			}
			got, err := c.PruneBuildCache(caller, tc.ids)
			wantCalls, wantBytes := 1, int64(123)
			if tc.ids != nil && len(tc.ids) == 0 {
				wantCalls, wantBytes = 0, 0
			}
			if err != nil || got != wantBytes || calls != wantCalls {
				t.Fatalf("bytes %d calls %d err %v", got, calls, err)
			}
		})
	}
	c := New("", time.Second)
	if got, err := c.PruneBuildCache(context.Background(), []string{}); got != 0 || err != nil {
		t.Fatalf("empty ids negotiated: %d %v", got, err)
	}
}

var dfKindFields = map[DFKind]struct{ legacy, usage string }{
	DFImages:     {"Images", "ImageUsage"},
	DFContainers: {"Containers", "ContainerUsage"},
	DFVolumes:    {"Volumes", "VolumeUsage"},
	DFBuildCache: {"BuildCache", "BuildCacheUsage"},
}

func dfFixture(t *testing.T, name string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Engines answer in three shapes: legacy fields only (below 1.52), both
// (1.52), and the per-kind usage objects only (1.53 and later).
func TestDiskUsageResponseShapes(t *testing.T) {
	for _, tc := range []struct {
		version, query string
		legacy, usage  bool
	}{
		{"1.47", "type=%s", true, false},
		{"1.52", "type=%s&verbose=1", true, true},
		{"1.53", "type=%s&verbose=1", false, true},
		{"1.57", "type=%s&verbose=1", false, true},
	} {
		for kind, field := range dfKindFields {
			t.Run(tc.version+"/"+string(kind), func(t *testing.T) {
				body := map[string]json.RawMessage{}
				if tc.legacy {
					body = dfFixture(t, "system_df_"+string(kind)+".json")
				}
				if tc.usage {
					if tc.legacy { // the usage object must win over the legacy field
						body[field.legacy] = json.RawMessage(`[]`)
					}
					body[field.usage] = dfFixture(t, "system_df_usage_"+string(kind)+".json")[field.usage]
				}
				var queries []string
				f := serveVer(t, tc.version, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					queries = append(queries, r.URL.RawQuery)
					_ = json.NewEncoder(w).Encode(body)
				}))
				got, err := New(f.sock, time.Second).DiskUsage(ctx(t), kind)
				if err != nil {
					t.Fatal(err)
				}
				wantQuery := fmt.Sprintf(tc.query, kind)
				if !reflect.DeepEqual(got.Kinds, []DFKind{kind}) || !reflect.DeepEqual(queries, []string{wantQuery}) {
					t.Fatalf("snapshot %+v queries %v", got, queries)
				}
				assertDFFixture(t, kind, got)
			})
		}
	}
}

func assertDFFixture(t *testing.T, kind DFKind, got DFSnapshot) {
	t.Helper()
	switch kind {
	case DFImages:
		if len(got.Images) != 2 || got.Images[0].ID != "img" || *got.Images[0].Size != 100 || *got.Images[0].SharedSize != 40 || got.Images[1].Size != nil {
			t.Fatalf("images %+v", got.Images)
		}
	case DFContainers:
		if len(got.Containers) != 1 || got.Containers[0].ID != "container" || *got.Containers[0].SizeRw != 20 {
			t.Fatalf("containers %+v", got.Containers)
		}
	case DFVolumes:
		if len(got.Volumes) != 2 || got.Volumes[0].UsageData.Size != 30 || got.Volumes[0].UsageData.RefCount != 0 || got.Volumes[1].UsageData != nil {
			t.Fatalf("volumes %+v", got.Volumes)
		}
	case DFBuildCache:
		if len(got.BuildCache) != 1 || got.BuildCache[0].ID != "cache" || *got.BuildCache[0].Size != 50 || !got.BuildCache[0].InUse || got.BuildCache[0].LastUsedAt == nil {
			t.Fatalf("cache %+v", got.BuildCache)
		}
	}
}

// Missing data must never read as "nothing uses disk".
func TestDiskUsageUnrecognisedResponse(t *testing.T) {
	for _, tc := range []struct{ name, version, body string }{
		{"empty object", "1.57", `{}`},
		{"legacy fields only", "1.57", `{"Volumes":[{"Name":"vol"}]}`},
		{"null usage", "1.57", `{"VolumeUsage":null}`},
		{"other kind only", "1.57", `{"ImageUsage":{}}`},
		{"items omitted", "1.57", `{"VolumeUsage":{"TotalCount":2,"TotalSize":30}}`},
		{"items truncated", "1.57", `{"VolumeUsage":{"TotalCount":2,"Items":[{"Name":"vol"}]}}`},
		{"empty object", "1.47", `{}`},
		{"usage shape below 1.52", "1.47", `{"VolumeUsage":{}}`},
		{"null document", "1.47", `null`},
	} {
		t.Run(tc.version+"/"+tc.name, func(t *testing.T) {
			f := serveVer(t, tc.version, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, tc.body)
			}))
			got, err := New(f.sock, time.Second).DiskUsage(ctx(t), DFVolumes)
			if err == nil || !strings.Contains(err.Error(), "system df") {
				t.Fatalf("snapshot %+v error %v", got, err)
			}
		})
	}
}

// The daemon omits zero counts and empty lists, so an empty object is a real "none".
func TestDiskUsageEmptyCategory(t *testing.T) {
	for _, tc := range []struct{ version, body string }{
		{"1.57", `{"VolumeUsage":{}}`},
		{"1.47", `{"Volumes":[]}`},
		{"1.47", `{"Volumes":null}`},
	} {
		f := serveVer(t, tc.version, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, tc.body)
		}))
		got, err := New(f.sock, time.Second).DiskUsage(ctx(t), DFVolumes)
		if err != nil || !reflect.DeepEqual(got.Kinds, []DFKind{DFVolumes}) || len(got.Volumes) != 0 {
			t.Fatalf("%s %s: %+v %v", tc.version, tc.body, got, err)
		}
	}
}

// A rejected type filter falls back to the full report, still verbose.
func TestDiskUsageVerboseFallback(t *testing.T) {
	var queries []string
	f := serveVer(t, "1.57", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queries = append(queries, r.URL.RawQuery)
		if r.URL.Query().Has("type") {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		body := map[string]json.RawMessage{}
		for kind, field := range dfKindFields {
			body[field.usage] = dfFixture(t, "system_df_usage_"+string(kind)+".json")[field.usage]
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	got, err := New(f.sock, time.Second).DiskUsage(ctx(t), DFVolumes)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Kinds) != 4 || !reflect.DeepEqual(queries, []string{"type=volume&verbose=1", "verbose=1"}) {
		t.Fatalf("snapshot %+v queries %v", got, queries)
	}
	for kind := range dfKindFields {
		assertDFFixture(t, kind, got)
	}
}
