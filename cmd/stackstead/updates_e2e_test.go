//go:build e2e

package main

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
)

const (
	e2eRegistryImage = "registry:2.8.3"
	e2eBaseImage     = "busybox:1.37"
)

// TestE2EImageUpdates follows a service through a check, an update, a failing
// update with its rollback, and a prune, against a registry of its own.
func TestE2EImageUpdates(t *testing.T) {
	socket := dockerSocket()
	if socket == "" {
		t.Skip("docker compose is not available")
	}
	var rnd [3]byte
	_, _ = rand.Read(rnd[:])
	name := fmt.Sprintf("e2e-updates-%x", rnd)
	registryName := name + "-registry"
	port := freePort(t)
	repo := fmt.Sprintf("127.0.0.1:%d/e2e/app", port)
	rollbackRef := "stackstead-rollback/" + name + "/web:previous"

	// Registered before anything is created, and only touches these names.
	t.Cleanup(func() {
		for _, id := range projectContainers(name) {
			_, _ = dockerOutput("rm", "-f", id)
		}
		_, _ = dockerOutput("network", "rm", name+"_default")
		_, _ = dockerOutput("rm", "-f", "-v", registryName)
		out, _ := dockerOutput("image", "ls", "-q", "--no-trunc", "--filter", "label=io.stackstead.e2e="+name)
		_, _ = dockerOutput("image", "rm", rollbackRef, repo+":1.0", repo+":1.1", repo+":held")
		for _, id := range strings.Fields(string(out)) {
			_, _ = dockerOutput("image", "rm", "-f", id)
		}
	})

	if out, err := dockerOutput("run", "-d", "--label", "io.stackstead.e2e=1", "--name", registryName,
		"-p", fmt.Sprintf("127.0.0.1:%d:5000", port), e2eRegistryImage); err != nil {
		t.Fatalf("start registry: %v: %s", err, out)
	}

	imageID := func(ref string) string {
		t.Helper()
		out, err := dockerOutput("image", "inspect", "--format", "{{.Id}}", ref)
		if err != nil {
			t.Fatalf("inspect %s: %v: %s", ref, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	// build makes an image that passes the healthcheck only when healthy.
	build := func(tag, revision string, healthy bool) string {
		t.Helper()
		dockerfile := fmt.Sprintf("FROM %s\nLABEL io.stackstead.e2e=%s org.opencontainers.image.revision=%s\n", e2eBaseImage, name, revision)
		if healthy {
			dockerfile += "RUN touch /ok\n"
		}
		dockerfile += "CMD [\"sleep\", \"3600\"]\n"
		cmd := exec.Command("docker", "build", "-q", "-t", repo+":"+tag, "-")
		cmd.Stdin = strings.NewReader(dockerfile)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v: %s", tag, err, out)
		}
		return imageID(repo + ":" + tag)
	}
	push := func(tag string) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for {
			out, err := dockerOutput("push", "-q", repo+":"+tag)
			if err == nil {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("push %s: %v: %s", tag, err, out)
			}
			time.Sleep(time.Second)
		}
	}
	// publish pushes a new build of a tag and leaves the local tag where it was,
	// as if someone else had pushed it.
	publish := func(tag, revision string, healthy bool) string {
		t.Helper()
		// Docker's containerd image store drops an image with its last tag, so
		// the current one is held by a second tag while the first moves.
		local, held := repo+":"+tag, repo+":held"
		if out, err := dockerOutput("tag", local, held); err != nil {
			t.Fatalf("hold the local image: %v: %s", err, out)
		}
		built := build(tag, revision, healthy)
		push(tag)
		if out, err := dockerOutput("tag", held, local); err != nil {
			t.Fatalf("restore the local tag: %v: %s", err, out)
		}
		if out, err := dockerOutput("image", "rm", held); err != nil {
			t.Fatalf("release the held tag: %v: %s", err, out)
		}
		return built
	}

	first := build("1.0", "one", true)
	push("1.0")
	build("1.1", "minor", true)
	push("1.1")

	srv := startServer(t, socket)
	c := newClient(t, srv.base)
	password := randomSecret(t)
	c.expect(204, "POST", "/api/setup", map[string]string{"username": "admin", "password": password, "setupToken": srv.setupToken(t)})
	c.expect(204, "POST", "/api/login", map[string]string{"username": "admin", "password": password})

	base := "/api/stacks/" + name
	c.expect(201, "POST", "/api/stacks", map[string]any{
		"name": name, "services": []any{map[string]any{"service": "web", "config": map[string]any{"image": repo + ":1.0"}}},
	})
	var compose apitypes.RawCompose
	if err := json.Unmarshal(c.expect(200, "GET", base+"/compose", nil), &compose); err != nil {
		t.Fatal(err)
	}
	content := fmt.Sprintf(`services:
  web:
    image: %s:1.0
    init: true
    pull_policy: always
    healthcheck:
      test: ["CMD", "test", "-f", "/ok"]
      interval: 1s
      retries: 2
`, repo)
	c.expect(200, "PUT", base+"/compose", map[string]string{"content": content, "hash": compose.Hash})

	wait := func(body []byte, wantState string) apitypes.Operation {
		t.Helper()
		var op apitypes.Operation
		if err := json.Unmarshal(body, &op); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(4 * time.Minute)
		for time.Now().Before(deadline) {
			if err := json.Unmarshal(c.expect(200, "GET", "/api/operations/"+op.ID, nil), &op); err != nil {
				t.Fatal(err)
			}
			if string(op.State) != "running" {
				if string(op.State) != wantState {
					t.Fatalf("%s finished as %q (%s), want %q", op.Action, op.State, op.Error, wantState)
				}
				return op
			}
			time.Sleep(time.Second)
		}
		t.Fatalf("%s did not finish", op.Action)
		return op
	}
	running := func() string {
		t.Helper()
		ids := projectContainers(name)
		if len(ids) != 1 {
			t.Fatalf("containers = %v", ids)
		}
		out, err := dockerOutput("inspect", "--format", "{{.Image}} {{.State.Running}}", ids[0])
		if err != nil {
			t.Fatalf("inspect container: %v: %s", err, out)
		}
		image, state, _ := strings.Cut(strings.TrimSpace(string(out)), " ")
		if state != "true" {
			t.Fatalf("container is not running")
		}
		return image
	}
	item := func() apitypes.ImageUpdate {
		t.Helper()
		var list apitypes.ImageUpdates
		if err := json.Unmarshal(c.expect(200, "GET", "/api/updates?stack="+name, nil), &list); err != nil {
			t.Fatal(err)
		}
		if len(list.Services) != 1 {
			t.Fatalf("services = %+v", list.Services)
		}
		return list.Services[0]
	}
	update := func(wantState string) apitypes.Operation {
		t.Helper()
		return wait(c.expect(202, "POST", base+"/updates", map[string]any{"services": []any{map[string]string{"service": "web"}}}), wantState)
	}

	wait(c.expect(202, "POST", base+"/actions/up", map[string]any{}), "succeeded")
	if got := running(); got != first {
		t.Fatalf("up runs %s, want %s", got, first)
	}

	second := publish("1.0", "two", true)
	c.expect(202, "POST", "/api/updates/check", map[string]any{"stack": name})
	deadline := time.Now().Add(time.Minute)
	got := item()
	for got.Status != "update_available" || got.NewerTags.Minor == "" {
		if time.Now().After(deadline) {
			t.Fatalf("check did not find the update: %+v", got)
		}
		time.Sleep(time.Second)
		got = item()
	}
	if got.NewerTags.Minor != "1.1" {
		t.Errorf("newer minor = %q", got.NewerTags.Minor)
	}

	update("succeeded")
	if got := running(); got != second {
		t.Fatalf("after the update: %s, want %s", got, second)
	}
	if got := imageID(rollbackRef); got != first {
		t.Errorf("rollback tag = %s, want %s", got, first)
	}
	protected := func(id string) bool {
		t.Helper()
		var images apitypes.StorageImages
		if err := json.Unmarshal(c.expect(200, "GET", "/api/storage/images", nil), &images); err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(images.Images, func(i apitypes.StorageImage) bool {
			return i.ID == id && i.Protection != nil && i.Protection.Reason == "rollback" && i.Protection.Stack == name
		})
	}
	// The storage lists are cached briefly.
	deadline = time.Now().Add(15 * time.Second)
	for !protected(first) {
		if time.Now().After(deadline) {
			t.Fatal("the rollback image is not shown as protected")
		}
		time.Sleep(time.Second)
	}

	// A build that never gets healthy is rolled back to the previous image.
	publish("1.0", "three", false)
	op := update("failed")
	if !strings.Contains(op.Error, "rolled back 1 service") {
		t.Errorf("error = %q", op.Error)
	}
	if got := running(); got != second {
		t.Fatalf("after the rollback: %s, want %s", got, second)
	}
	if got := item(); got.LastRun == nil || got.LastRun.Result != "rolled_back" {
		t.Errorf("last run = %+v", got.LastRun)
	}

	if out, err := dockerOutput("image", "prune", "-f"); err != nil {
		t.Fatalf("prune: %v: %s", err, out)
	}
	if got := imageID(rollbackRef); got != second {
		t.Errorf("rollback image after prune = %s, want %s", got, second)
	}

	// A service in web's network namespace has to move to web's new container,
	// and a policy that would skip the pull must not keep the old image.
	if err := json.Unmarshal(c.expect(200, "GET", base+"/compose", nil), &compose); err != nil {
		t.Fatal(err)
	}
	content = strings.Replace(compose.Content, "pull_policy: always", "pull_policy: missing", 1) + fmt.Sprintf(`  side:
    image: %s
    init: true
    command: ["sleep", "3600"]
    network_mode: service:web
`, e2eBaseImage)
	c.expect(200, "PUT", base+"/compose", map[string]string{"content": content, "hash": compose.Hash})
	wait(c.expect(202, "POST", base+"/actions/up", map[string]any{}), "succeeded")
	service := func(svc, format string) string {
		t.Helper()
		ids, err := dockerOutput("ps", "-q", "--no-trunc", "--filter", "label=com.docker.compose.project="+name, "--filter", "label=com.docker.compose.service="+svc)
		if err != nil || len(strings.Fields(string(ids))) != 1 {
			t.Fatalf("running containers of %s = %q, %v", svc, ids, err)
		}
		out, err := dockerOutput("inspect", "--format", format, strings.TrimSpace(string(ids)))
		if err != nil {
			t.Fatalf("inspect %s: %v: %s", svc, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	fourth := publish("1.0", "four", true)
	update("succeeded")
	if got := service("web", "{{.Image}}"); got != fourth {
		t.Errorf("web runs %s, want %s", got, fourth)
	}
	if got, want := service("side", "{{.HostConfig.NetworkMode}}"), "container:"+service("web", "{{.Id}}"); got != want {
		t.Errorf("side uses the network of %s, want %s", got, want)
	}
}
