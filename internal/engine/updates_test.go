package engine

import (
	"context"
	"io"
	"net/http"
	"net/netip"
	"reflect"
	"testing"
	"time"
)

func TestInspectHealthcheckNoneAndDurations(t *testing.T) {
	bodies := map[string]string{
		"set":    `{"Id":"a","RestartCount":3,"Config":{"Healthcheck":{"Test":["CMD","true"],"Interval":10000000000,"Timeout":2000000000,"StartPeriod":5000000000,"Retries":4}}}`,
		"none":   `{"Id":"b","Config":{"Healthcheck":{"Test":["NONE"]}}}`,
		"empty":  `{"Id":"c","Config":{"Healthcheck":{"Interval":10000000000}}}`,
		"absent": `{"Id":"d","Config":{}}`,
	}
	c := opsClient(t, func(w http.ResponseWriter, r *http.Request) {
		for name, body := range bodies {
			if r.URL.Path == "/v1.41/containers/"+name+"/json" {
				io.WriteString(w, body)
				return
			}
		}
		w.WriteHeader(http.StatusNotFound)
	})
	got, err := c.InspectContainer(context.Background(), "set")
	if err != nil {
		t.Fatal(err)
	}
	want := &HealthConfig{Interval: 10 * time.Second, Timeout: 2 * time.Second, StartPeriod: 5 * time.Second, Retries: 4}
	if !reflect.DeepEqual(got.Healthcheck, want) || got.RestartCount != 3 {
		t.Fatalf("healthcheck = %+v restarts = %d, want %+v 3", got.Healthcheck, got.RestartCount, want)
	}
	for _, name := range []string{"none", "empty", "absent"} {
		got, err := c.InspectContainer(context.Background(), name)
		if err != nil {
			t.Fatal(err)
		}
		if got.Healthcheck != nil {
			t.Errorf("%s: healthcheck = %+v, want nil", name, got.Healthcheck)
		}
	}
}

func TestRegistryConfigInsecureAndPlatform(t *testing.T) {
	calls := 0
	c := opsClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		io.WriteString(w, `{"OSType":"linux","Architecture":"aarch64","RegistryConfig":{
			"InsecureRegistryCIDRs":["127.0.0.0/8","bogus"],
			"IndexConfigs":{"docker.io":{"Secure":true},"reg.lan:5000":{"Secure":false},"a.lan":{"Secure":false}}}}`)
	})
	got, err := c.RegistryConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := RegistryConfig{InsecureHosts: []string{"a.lan", "reg.lan:5000"}, InsecureCIDRs: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Platform: "linux/arm64/v8"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("config = %+v, want %+v", got, want)
	}
	if _, err := c.RegistryConfig(context.Background()); err != nil || calls != 1 {
		t.Fatalf("second read: err %v, calls %d, want a cached answer", err, calls)
	}
}

func TestPlatformNames(t *testing.T) {
	for arch, want := range map[string]string{"x86_64": "linux/amd64", "aarch64": "linux/arm64/v8", "armv7l": "linux/arm/v7",
		"armv6l": "linux/arm/v6", "i686": "linux/386", "riscv64": "linux/riscv64", "s390x": "linux/s390x"} {
		if got := platformName("linux", arch); got != want {
			t.Errorf("platformName(%q) = %q, want %q", arch, got, want)
		}
	}
}
