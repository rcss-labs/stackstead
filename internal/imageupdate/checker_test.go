package imageupdate

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/apitypes"
	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

func (e *env) check(t *testing.T) {
	t.Helper()
	e.svc.runCheck(context.Background(), "")
}

func (e *env) item(t *testing.T, stack, service string) apitypes.ImageUpdate {
	t.Helper()
	list, err := e.svc.List(context.Background(), stack)
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range list {
		if it.Service == service {
			return it
		}
	}
	t.Fatalf("no item %s/%s in %+v", stack, service, list)
	return apitypes.ImageUpdate{}
}

func TestCheckerStatuses(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", `services:
  current:
    image: app:1
  stale:
    image: db:2
  off:
    image: cache:3
  pinned:
    image: web:1@sha256:0000000000000000000000000000000000000000000000000000000000000000
  built:
    build: ./x
  local:
    image: mine:1
  stopped:
    image: tool:1.0.0
  library:
    image: stackstead.invalid/0123456789ab/thing:1
  broken:
    image: gone:1
`)
	e.deployed("app:1", "s", "current", "app-a", "healthy")
	e.deployed("db:2", "s", "stale", "db-a", "healthy")
	e.publish("db:2", "db-b", "healthy")
	e.deployed("cache:3", "s", "off", "cache-a", "healthy")
	e.deployed("mine:1", "s", "local", "built-mine", "none")
	e.publish("tool:1.0.0", "tool-a", "none")
	e.remoteTags["docker.io/library/tool"] = []string{"1.0.0", "1.0.4", "1.2.0", "3.0.0", "latest"}
	broken := e.build("gone:1", "gone-a", "none")
	e.pulled("gone:1", broken)
	e.run("s", "broken", broken)
	if err := e.store.SetPolicy(context.Background(), "s", "off", PolicyOff); err != nil {
		t.Fatal(err)
	}
	e.check(t)

	want := map[string]string{"current": "up_to_date", "stale": "update_available", "off": "off", "pinned": "pinned",
		"built": "build_only", "local": "local_only", "stopped": "not_deployed", "library": "library", "broken": "error"}
	for service, status := range want {
		if got := e.item(t, "s", service).Status; got != status {
			t.Errorf("%s: status = %q, want %q", service, got, status)
		}
	}
	for _, r := range e.requests() {
		for _, private := range []string{"cache", "mine", "web", "thing"} {
			if strings.Contains(r, "/"+private) {
				t.Errorf("registry was asked about %q: %s", private, r)
			}
		}
	}
	stale := e.item(t, "s", "stale")
	if stale.Available == nil || stale.Available.Version != "db-b" || stale.Current == nil || stale.Current.Version != "db-a" || stale.HasHealthcheck == nil || !*stale.HasHealthcheck {
		t.Errorf("stale = %+v current %+v available %+v", stale, stale.Current, stale.Available)
	}
	if got := e.item(t, "s", "stopped").NewerTags; got != (apitypes.ImageNewerTags{Patch: "1.0.4", Minor: "1.2.0", Major: "3.0.0"}) {
		t.Errorf("newer tags = %+v", got)
	}
	if got := e.item(t, "s", "broken"); got.ErrorKind != "not_found" || got.Error == "" {
		t.Errorf("broken = %q %q", got.ErrorKind, got.Error)
	}
}

func TestCheckerDedupesByReference(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "a", "services:\n  web:\n    image: nginx:1.27\n")
	e.stack(t, "b", "services:\n  web:\n    image: docker.io/library/nginx:1.27\n")
	img := e.deployed("nginx:1.27", "a", "web", "n-a", "none")
	e.run("b", "web", img)
	e.check(t)
	heads := 0
	for _, r := range e.requests() {
		if strings.HasPrefix(r, "HEAD") {
			heads++
		}
	}
	if heads != 1 {
		t.Fatalf("requests = %v, want one HEAD", e.requests())
	}
}

// The image was pulled by its platform digest; the index digest differs.
func TestCheckerPlatformFallbackAndDetailsOncePerDigest(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: app:1\n")
	e.deployed("app:1", "s", "web", "a", "none")
	e.check(t)
	if got := e.item(t, "s", "web").Status; got != "up_to_date" {
		t.Fatalf("status = %q, want up_to_date via the platform manifest", got)
	}
	e.publish("app:1", "b", "none")
	e.clock.Advance(time.Hour)
	e.check(t)
	e.clock.Advance(time.Hour)
	e.check(t)
	blobs := 0
	for _, r := range e.requests() {
		if strings.HasPrefix(r, "BLOB") {
			blobs++
		}
	}
	if blobs != 2 { // once for the first digest, once for the new one
		t.Fatalf("config blobs fetched %d times: %v", blobs, e.requests())
	}
}

func TestCheckReusesFreshResults(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: app:1\n")
	e.deployed("app:1", "s", "web", "a", "none")
	e.check(t)
	first := len(e.requests())
	e.clock.Advance(4 * time.Minute)
	e.check(t)
	if len(e.requests()) != first {
		t.Fatalf("checked again after 4 minutes: %v", e.requests())
	}
	e.clock.Advance(2 * time.Minute)
	e.check(t)
	if len(e.requests()) == first {
		t.Fatal("not checked again after 6 minutes")
	}
}

func TestRateLimitKeepsEarlierResultWithReason(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: app:1\n")
	e.deployed("app:1", "s", "web", "a", "healthy")
	e.publish("app:1", "b", "healthy")
	e.check(t)
	e.registryErr["docker.io/library/app:1"] = &regclient.Error{Kind: regclient.KindRateLimited, Msg: "docker.io rate limit reached"}
	e.clock.Advance(time.Hour)
	e.check(t)
	got := e.item(t, "s", "web")
	if got.Status != "update_available" || got.ErrorKind != "rate_limited" || got.Error == "" || got.Available == nil || got.Available.Version != "b" {
		t.Fatalf("item = %+v available %+v", got, got.Available)
	}
}

func TestSkipHidesOnlyThatDigest(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.stack(t, "s", "services:\n  web:\n    image: app:1\n")
	e.deployed("app:1", "s", "web", "a", "none")
	b := e.publish("app:1", "b", "none")
	e.check(t)
	if _, err := e.svc.SetSkip(ctx, "s", "web", "sha256:other", ""); err == nil {
		t.Fatal("skipping a digest that is not available was accepted")
	}
	it, err := e.svc.SetSkip(ctx, "s", "web", b.index(), "")
	if err != nil || it.Status != "skipped" || it.Skipped.Digest != b.index() {
		t.Fatalf("skip = %+v, %v", it, err)
	}
	e.publish("app:1", "c", "none")
	e.clock.Advance(time.Hour)
	e.check(t)
	if got := e.item(t, "s", "web").Status; got != "update_available" {
		t.Fatalf("status after a newer build = %q", got)
	}
}

func TestListWithDockerDownKeepsStoredResults(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: app:1\n")
	e.deployed("app:1", "s", "web", "a", "none")
	e.publish("app:1", "b", "none")
	e.check(t)
	e.down = true
	got := e.item(t, "s", "web")
	if got.Current != nil || got.CheckedAt == nil || got.Rollback.Available {
		t.Fatalf("item = %+v", got)
	}
	if !slices.Contains([]string{"update_available", "up_to_date", "unchecked"}, got.Status) {
		t.Fatalf("status = %q", got.Status)
	}
}

// interval 10s, timeout 5s, retries 2: what the gate would wait.
func TestHealthTimeoutSeconds(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  checked:\n    image: a:1\n  plain:\n    image: b:1\n  absent:\n    image: c:1\n")
	e.deployed("a:1", "s", "checked", "a", "healthy")
	e.deployed("b:1", "s", "plain", "b", "none")
	if got := e.item(t, "s", "checked").HealthTimeoutSeconds; got == nil || *got != 75 {
		t.Errorf("checked = %v, want 75", got)
	}
	for _, service := range []string{"plain", "absent"} {
		if got := e.item(t, "s", service).HealthTimeoutSeconds; got != nil {
			t.Errorf("%s = %v, want null", service, *got)
		}
	}
	// Without a container nobody knows whether there is a healthcheck.
	for service, want := range map[string]string{"checked": "true", "plain": "false", "absent": "null"} {
		got := "null"
		if h := e.item(t, "s", service).HasHealthcheck; h != nil {
			got = strconv.FormatBool(*h)
		}
		if got != want {
			t.Errorf("%s: hasHealthcheck = %s, want %s", service, got, want)
		}
	}
}

func TestChangesOfANewerTagAreFetchedOnce(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.stack(t, "s", "services:\n  web:\n    image: web:1.0\n")
	e.deployed("web:1.0", "s", "web", "old", "none")
	next := e.publish("web:1.1", "new", "none")
	e.remoteTags["docker.io/library/web"] = []string{"1.0", "1.1"}
	e.check(t)
	for range 2 {
		got, err := e.svc.Changes(ctx, "s", "web", "1.1")
		if err != nil || got.Digest != next.index() || got.Version != "new" {
			t.Fatalf("changes = %+v, %v", got, err)
		}
	}
	blobs := 0
	for _, r := range e.requests() {
		if r == "BLOB docker.io/library/web:1.1" {
			blobs++
		}
	}
	if blobs != 1 {
		t.Errorf("blob fetched %d times", blobs)
	}
	if _, err := e.svc.Changes(ctx, "s", "web", "9.9"); err == nil {
		t.Error("a tag that is not offered was looked up")
	}
}

// Docker records the index digest after a pull by tag and the platform digest
// after a pull by platform digest; either means the image is current.
func TestLocalImageMatchesEitherDigest(t *testing.T) {
	check := Check{RemoteDigest: "sha256:index", Details: CheckDetails{For: "sha256:index", PlatformDigest: "sha256:platform"}}
	for _, local := range []string{"sha256:index", "sha256:platform"} {
		if !matches("sha256:id", []string{local}, check) {
			t.Errorf("%s reads as out of date", local)
		}
	}
	if matches("sha256:id", []string{"sha256:other"}, check) {
		t.Error("another digest reads as current")
	}
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n")
	e.deployed("web:1", "s", "web", "same", "none")
	e.publish("web:1", "same", "none") // the local image only has the platform digest
	e.check(t)
	if got := e.item(t, "s", "web").Status; got != "up_to_date" {
		t.Errorf("status = %q", got)
	}
}

func TestAnImageNamedByItsIDIsLocal(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: "+strings.Repeat("ab", 32)+"\n")
	e.check(t)
	if got := e.item(t, "s", "web").Status; got != "local_only" {
		t.Errorf("status = %q", got)
	}
}

func TestRegistryFailuresKeepTheEarlierResultAndSayWhy(t *testing.T) {
	for kind, hint := range map[regclient.Kind]string{
		regclient.KindNetwork:  "",
		regclient.KindAuth:     "sudo -u stackstead -H docker login docker.io",
		regclient.KindNotFound: "",
	} {
		e := newEnv(t)
		e.stack(t, "s", "services:\n  web:\n    image: web:1\n")
		e.deployed("web:1", "s", "web", "a", "none")
		next := e.publish("web:1", "b", "none")
		e.check(t)
		e.clock.Advance(time.Hour)
		e.registryErr["docker.io/library/web:1"] = &regclient.Error{Kind: kind, Msg: "no"}
		e.check(t)
		got := e.item(t, "s", "web")
		if got.ErrorKind != string(kind) || got.Status != "update_available" || got.Available == nil || got.Available.Digest != next.index() || !strings.Contains(got.Error, hint) {
			t.Errorf("%s: item = %+v", kind, got)
		}
	}
}

func TestCheckStoresRemoteResultsWhileDockerIsDown(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n")
	e.deployed("web:1", "s", "web", "a", "none")
	e.publish("web:1", "b", "none")
	e.down = true
	e.check(t)
	e.down = false
	if got := e.item(t, "s", "web"); got.Status != "update_available" || got.CheckedAt == nil {
		t.Errorf("item = %+v", got)
	}
}

// The service's own pull_policy must not pull the bad build again on rollback.
func TestRollbackNeverPullsDespitePullPolicyAlways(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n    pull_policy: always\n")
	e.deployed("web:1", "s", "web", "old", "healthy")
	e.publish("web:1", "new", "unhealthy")
	e.check(t)
	e.update(t, auto("s", "web"))
	expect(t, "compose", e.composeCalls(), []string{"pull -- web", upArgs + "web", upArgs + "web"})
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

// Docker's containerd image store gives an image built here a repository digest
// too. Its name may also exist on Docker Hub, and an update would then replace
// the user's own build with that image.
func TestAnImageComposeBuiltHereIsLocal(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  own:\n    image: app:1\n    build: ./app\n  pulled:\n    image: tool:1\n    build: ./tool\n")
	own := e.deployed("app:1", "s", "own", "mine", "none")
	own.labels["com.docker.compose.project"] = "s"
	e.deployed("tool:1", "s", "pulled", "theirs", "none")
	e.publish("app:1", "a stranger's", "none")
	e.publish("tool:1", "theirs too", "none")
	e.check(t)
	if got := e.item(t, "s", "own").Status; got != "local_only" {
		t.Errorf("built here: status = %q", got)
	}
	if got := e.item(t, "s", "pulled").Status; got != "update_available" {
		t.Errorf("pulled although it could be built: status = %q", got)
	}
	for _, r := range e.requests() {
		if strings.Contains(r, "library/app") {
			t.Errorf("asked a registry about it: %s", r)
		}
	}
}

// Updating one stack moves the tag another stack uses too. That one still runs
// a registry image and must be offered the update.
func TestAContainerWhoseTagMovedOnIsNotLocal(t *testing.T) {
	e := newEnv(t)
	e.containerd = true
	for _, name := range []string{"a", "b"} {
		e.stack(t, name, "services:\n  web:\n    image: web:1\n")
		e.deployed("web:1", name, "web", "old", "healthy")
	}
	next := e.publish("web:1", "new", "healthy")
	e.check(t)
	e.update(t, auto("a", "web"))
	got := e.item(t, "b", "web")
	if got.Status != "update_available" || got.Available == nil || got.Available.Digest != next.imageID() || got.Current.Digest != (fakeImage{name: "old"}).imageID() {
		t.Errorf("item = %+v", got)
	}
	if op, out := e.update(t, auto("b", "web")); op.State != stacks.OpSucceeded {
		t.Errorf("op = %+v\n%s", op, out)
	}
}

// An index gets a new digest when any of its platforms is rebuilt.
func TestARebuildForAnotherPlatformIsNoUpdate(t *testing.T) {
	check := Check{RemoteDigest: "sha256:new-index", Details: CheckDetails{For: "sha256:new-index", PlatformDigest: "sha256:platform", ConfigDigest: "sha256:image"}}
	if !matches("sha256:image", []string{"sha256:old-index"}, check) {
		t.Error("the image this host already has reads as out of date")
	}
	if matches("sha256:other", []string{"sha256:old-index"}, check) {
		t.Error("another image reads as current")
	}
	e := newEnv(t)
	one(t, e, "healthy")
	stored, _, err := e.store.Check(context.Background(), "docker.io/library/web:1", "linux/amd64")
	if err != nil || stored.Details.ConfigDigest != (fakeImage{name: "new"}).imageID() {
		t.Errorf("stored check = %+v, %v", stored, err)
	}
}
