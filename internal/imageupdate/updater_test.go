package imageupdate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/composecli"
	"github.com/rcss-labs/stackstead/internal/composefile"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/stacks"
)

func (e *env) update(t *testing.T, req Request) (stacks.Operation, string) {
	t.Helper()
	op, err := e.svc.Start(context.Background(), req)
	if err != nil {
		t.Fatalf("start update: %v", err)
	}
	return e.wait(t, op)
}

func (e *env) rollback(t *testing.T, stack, service string) (stacks.Operation, string) {
	t.Helper()
	op, err := e.svc.Rollback(context.Background(), stack, service)
	if err != nil {
		t.Fatalf("start rollback: %v", err)
	}
	return e.wait(t, op)
}

func (e *env) wait(t *testing.T, op stacks.Operation) (stacks.Operation, string) {
	t.Helper()
	e.ops.Wait(op.ID)
	final, err := e.ops.Get(op.ID)
	if err != nil {
		t.Fatal(err)
	}
	lines, _ := e.ops.Lines(op.ID)
	return final, strings.Join(lines, "\n")
}

func auto(stack string, services ...string) Request {
	r := Request{Stack: stack, AutoRollback: true}
	for _, s := range services {
		r.Services = append(r.Services, Target{Service: s})
	}
	return r
}

func (e *env) results(t *testing.T, stack string) map[string]string {
	t.Helper()
	runs, err := e.store.History(context.Background(), stack, 1)
	if err != nil || len(runs) != 1 {
		t.Fatalf("history = %v, %v", runs, err)
	}
	out := map[string]string{}
	for _, it := range runs[0].Items {
		out[it.Service] = it.Result
	}
	return out
}

func (e *env) composeCalls() []string {
	var out []string
	for _, c := range e.recorded() {
		if strings.HasPrefix(c, "compose ") {
			out = append(out, strings.TrimPrefix(c, "compose "))
		}
	}
	return out
}

// two deploys a db and a web that depends on it, both with a newer build.
func two(t *testing.T, e *env, webNew, dbNew string) {
	t.Helper()
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n    depends_on: [zdb]\n  zdb:\n    image: db:1\n")
	e.deployed("db:1", "s", "zdb", "db-old", "healthy")
	e.deployed("web:1", "s", "web", "web-old", "healthy")
	e.publish("db:1", "db-new", dbNew)
	e.publish("web:1", "web-new", webNew)
	e.check(t)
}

func one(t *testing.T, e *env, newHealth string) {
	t.Helper()
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n")
	e.deployed("web:1", "s", "web", "old", "healthy")
	e.publish("web:1", "new", newHealth)
	e.check(t)
}

func expect(t *testing.T, name string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s =\n  %s\nwant\n  %s", name, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

const upArgs = "up -d --no-deps --no-build --pull never -- "

func TestUpdateFollowsDependsOnAndTagsBeforePull(t *testing.T) {
	e := newEnv(t)
	two(t, e, "healthy", "healthy")
	op, out := e.update(t, auto("s")) // empty services = everything available
	if op.State != stacks.OpSucceeded || op.Action != "update" {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "calls", e.recorded(), []string{
		"tag db-old stackstead-rollback/s/zdb:previous", "compose pull -- zdb", "compose " + upArgs + "zdb",
		"tag web-old stackstead-rollback/s/web:previous", "compose pull -- web", "compose " + upArgs + "web",
	})
	expect(t, "web", e.running("s", "web"), []string{"web-new"})
	it := e.item(t, "s", "web")
	if it.Status != "up_to_date" || !it.Rollback.Available || it.LastRun == nil || it.LastRun.Result != ResultUpdated || it.LastRun.OpID != op.ID {
		t.Errorf("item = %+v lastRun %+v", it, it.LastRun)
	}
}

func TestUnchangedPullSkipsRecreateAndKeepsEarlierRollback(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.update(t, auto("s", "web"))
	before := len(e.recorded())
	op, out := e.update(t, auto("s", "web"))
	if op.State != stacks.OpSucceeded {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	for _, c := range e.recorded()[before:] {
		if strings.HasPrefix(c, "compose up") {
			t.Errorf("recreated although nothing changed: %s", c)
		}
	}
	if got := e.tagged("stackstead-rollback/s/web:previous"); got != "old" {
		t.Errorf("rollback tag = %q, want the earlier image", got)
	}
	if r, _, _ := e.store.Rollback(context.Background(), "s", "web"); r.ImageID != (fakeImage{name: "old"}).imageID() {
		t.Errorf("rollback row moved: %+v", r)
	}
	if got := e.results(t, "s")["web"]; got != ResultUnchanged {
		t.Errorf("result = %q", got)
	}
}

func TestAutoRollbackRestoresAllServicesInReverseOrder(t *testing.T) {
	e := newEnv(t)
	two(t, e, "unhealthy", "healthy")
	op, out := e.update(t, auto("s"))
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, "web: ") || !strings.Contains(op.Error, "unhealthy") || !strings.Contains(op.Error, "rolled back 2 services") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "compose", e.composeCalls(), []string{"pull -- zdb", upArgs + "zdb", "pull -- web", upArgs + "web", upArgs + "web", upArgs + "zdb"})
	expect(t, "web", e.running("s", "web"), []string{"web-old"})
	expect(t, "zdb", e.running("s", "zdb"), []string{"db-old"})
	if e.tagged("web:1") != "web-old" || e.tagged("db:1") != "db-old" {
		t.Errorf("tags = %q %q", e.tagged("web:1"), e.tagged("db:1"))
	}
	if got := e.results(t, "s"); got["web"] != ResultRolledBack || got["zdb"] != ResultRolledBack {
		t.Errorf("results = %v", got)
	}
	it := e.item(t, "s", "web")
	if it.Status != "update_available" || it.LastRun.Result != ResultRolledBack || it.Rollback.Available {
		t.Errorf("item = %+v lastRun %+v", it, it.LastRun)
	}
}

func TestAutoRollbackOffStopsWithoutRollback(t *testing.T) {
	e := newEnv(t)
	two(t, e, "healthy", "unhealthy")
	req := auto("s")
	req.AutoRollback = false
	op, out := e.update(t, req)
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, "rollback available") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "compose", e.composeCalls(), []string{"pull -- zdb", upArgs + "zdb"})
	expect(t, "zdb", e.running("s", "zdb"), []string{"db-new"})
	expect(t, "web", e.running("s", "web"), []string{"web-old"})
	if !e.item(t, "s", "zdb").Rollback.Available {
		t.Error("rollback not offered")
	}
}

func TestManualRollback(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.update(t, auto("s", "web"))
	op, out := e.rollback(t, "s", "web")
	if op.State != stacks.OpSucceeded || op.Action != "rollback" || op.Service != "web" {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
	var refusal *Refusal
	if _, err := e.svc.Rollback(context.Background(), "s", "web"); !errors.As(err, &refusal) {
		t.Errorf("second rollback err = %v, want a refusal", err)
	}
}

func TestPullFailureRollsBackEarlierServicesAndLeavesTheFailingOne(t *testing.T) {
	e := newEnv(t)
	two(t, e, "healthy", "healthy")
	e.pullErr["web"] = errors.New("manifest unknown")
	op, out := e.update(t, auto("s"))
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, "manifest unknown") || !strings.Contains(op.Error, "rolled back 1 service") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "compose", e.composeCalls(), []string{"pull -- zdb", upArgs + "zdb", "pull -- web", upArgs + "zdb"})
	expect(t, "zdb", e.running("s", "zdb"), []string{"db-old"})
	if _, found, _ := e.store.Rollback(context.Background(), "s", "web"); found {
		t.Error("a rollback row was left for the service that was never changed")
	}
	if got := e.results(t, "s"); got["web"] != ResultFailed {
		t.Errorf("results = %v", got)
	}
}

func TestFailedUpLeavesNoServiceWithoutAContainer(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.upErr["web"] = errors.New("port is already allocated")
	op, out := e.update(t, auto("s", "web"))
	if op.State != stacks.OpFailed {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestFailedUpWithoutAutoRollbackCanBeRolledBack(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.upErr["web"] = errors.New("port is already allocated")
	req := auto("s", "web")
	req.AutoRollback = false
	e.update(t, req)
	if !e.item(t, "s", "web").Rollback.Available {
		t.Fatal("a service left without a container offers no rollback")
	}
	if op, out := e.rollback(t, "s", "web"); op.State != stacks.OpSucceeded {
		t.Fatalf("rollback = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestRollbackRepullsByDigestWhenTheImageWasPruned(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.update(t, auto("s", "web"))
	e.prune(fakeImage{name: "old"})
	op, out := e.rollback(t, "s", "web")
	if op.State != stacks.OpSucceeded {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	if !slices.Contains(e.composeCalls(), "-f OVERRIDE pull -- web") {
		t.Errorf("calls = %v, want a pull by digest", e.recorded())
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestFailingRollbackIsReportedAndKeepsTheGoodImage(t *testing.T) {
	e := newEnv(t)
	two(t, e, "unhealthy", "healthy")
	e.onRun = func(_ context.Context, args []string) {
		// The old web image goes away just before the health gate fails.
		if args[0] == "up" && args[len(args)-1] == "web" {
			old := fakeImage{name: "web-old", repo: "docker.io/library/web"}
			e.prune(old)
			e.mu.Lock()
			delete(e.images, old.imageID()) // and the registry no longer has it
			e.mu.Unlock()
		}
	}
	op, out := e.update(t, auto("s"))
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, "rollback of web failed") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	got := e.results(t, "s")
	if got["web"] != ResultRollbackFailed || got["zdb"] != ResultRolledBack {
		t.Errorf("results = %v; one failed rollback must not stop the others", got)
	}
	if it := e.item(t, "s", "web"); it.LastRun.Result != ResultRollbackFailed {
		t.Errorf("lastRun = %+v", it.LastRun)
	}
}

func TestUpdateAfterAFailureDoesNotReplaceTheGoodRollbackImage(t *testing.T) {
	e := newEnv(t)
	one(t, e, "unhealthy")
	req := auto("s", "web")
	req.AutoRollback = false
	e.update(t, req) // web now runs the bad build
	e.publish("web:1", "newer", "unhealthy")
	e.update(t, req)
	if got := e.tagged("stackstead-rollback/s/web:previous"); got != "old" {
		t.Fatalf("rollback tag = %q, want the last good image", got)
	}
	e.publish("web:1", "newest", "unhealthy")
	e.update(t, auto("s", "web"))
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestCancelDuringTheGateRollsBack(t *testing.T) {
	e := newEnv(t)
	one(t, e, "starting")
	ids := make(chan string, 1)
	e.onInspect = func(_, image string) {
		if image == "new" {
			select {
			case id := <-ids:
				_ = e.ops.Cancel(id)
			default:
			}
		}
	}
	op, err := e.svc.Start(context.Background(), auto("s", "web"))
	if err != nil {
		t.Fatal(err)
	}
	ids <- op.ID
	final, out := e.wait(t, op)
	if final.State != stacks.OpCancelled {
		t.Fatalf("op = %+v\n%s", final, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
	if got := e.results(t, "s")["web"]; got != ResultRolledBack {
		t.Errorf("result = %q\n%s", got, out)
	}
}

// Cancelling while compose recreates must not kill it half way.
func TestCancelDuringUpLetsItFinishThenRollsBack(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	var opID string
	var upCtx error
	var once sync.Once
	ready := make(chan struct{})
	e.onRun = func(ctx context.Context, args []string) {
		if args[0] == "pull" {
			<-ready // until the operation id is known
			return
		}
		once.Do(func() {
			_ = e.ops.Cancel(opID)
			upCtx = ctx.Err()
		})
	}
	op, err := e.svc.Start(context.Background(), auto("s", "web"))
	if err != nil {
		t.Fatal(err)
	}
	opID = op.ID
	close(ready)
	final, out := e.wait(t, op)
	if upCtx != nil {
		t.Errorf("up saw %v", upCtx)
	}
	if final.State != stacks.OpCancelled {
		t.Fatalf("op = %+v\n%s", final, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestShutdownDuringUpdateLeavesTheOldContainer(t *testing.T) {
	e := newEnv(t)
	one(t, e, "starting")
	gate := make(chan struct{})
	var once sync.Once
	e.onInspect = func(_, image string) {
		if image == "new" {
			once.Do(func() { close(gate) })
		}
	}
	op, err := e.svc.Start(context.Background(), auto("s", "web"))
	if err != nil {
		t.Fatal(err)
	}
	<-gate
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	e.ops.Shutdown(ctx)
	_, out := e.wait(t, op)
	expect(t, "web", e.running("s", "web"), []string{"old"})
	if got := e.results(t, "s")["web"]; got != ResultRolledBack {
		t.Errorf("result = %q\n%s", got, out)
	}
}

func TestScaledServiceKeepsItsReplicasAndGatesEveryOne(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n")
	old := e.deployed("web:1", "s", "web", "old", "healthy")
	e.run("s", "web", old)
	e.publish("web:1", "new", "healthy")
	e.check(t)
	op, out := e.update(t, auto("s", "web"))
	if op.State != stacks.OpSucceeded {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "compose", e.composeCalls(), []string{"pull -- web", "up -d --no-deps --no-build --pull never --scale web=2 -- web"})
	expect(t, "web", e.running("s", "web"), []string{"new", "new"})
}

func TestRollbackNamesOtherUsersOfTheSameTag(t *testing.T) {
	e := newEnv(t)
	one(t, e, "unhealthy")
	e.stack(t, "other", "services:\n  api:\n    image: web:1\n")
	e.run("other", "api", e.images[(fakeImage{name: "new"}).imageID()])
	_, out := e.update(t, auto("s", "web"))
	if !strings.Contains(out, "other/api") {
		t.Fatalf("output does not say that re-tagging affects other/api:\n%s", out)
	}
	expect(t, "other", e.running("other", "api"), []string{"new"})
}

func tagChange(t *testing.T, e *env, newHealth string) string {
	t.Helper()
	e.stack(t, "s", "# keep me\nservices:\n  web:\n    image: web:1.0\n")
	e.deployed("web:1.0", "s", "web", "old", "healthy")
	e.publish("web:1.1", "new", newHealth)
	e.remoteTags["docker.io/library/web"] = []string{"1.0", "1.1"}
	e.check(t)
	_, hash, err := (&fakeStacks{w: e.world, reg: e.reg}).Raw(context.Background(), "s")
	if err != nil {
		t.Fatal(err)
	}
	return hash
}

func tagRequest(hash string) Request {
	return Request{Stack: "s", AutoRollback: true, Hash: hash, Services: []Target{{Service: "web", Tag: "1.1"}}}
}

func TestTagChangeWritesTheFileAndItsRollbackRevertsIt(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "unhealthy")
	original := e.file(t, "s")
	content, got, err := e.svc.Preview(context.Background(), tagRequest(hash))
	if err != nil || got != hash || !strings.Contains(string(content), "web:1.1") || e.file(t, "s") != original {
		t.Fatalf("preview = %q %q %v", content, got, err)
	}
	op, out := e.update(t, tagRequest(hash))
	if op.State != stacks.OpFailed {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	if e.file(t, "s") != original {
		t.Errorf("file = %q", e.file(t, "s"))
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
	if got := e.results(t, "s")["web"]; got != ResultRolledBack {
		t.Errorf("result = %q", got)
	}
}

func TestTagChangeManualRollback(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "healthy")
	original := e.file(t, "s")
	if op, out := e.update(t, tagRequest(hash)); op.State != stacks.OpSucceeded || !strings.Contains(e.file(t, "s"), "web:1.1") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	if op, out := e.rollback(t, "s", "web"); op.State != stacks.OpSucceeded {
		t.Fatalf("rollback = %+v\n%s", op, out)
	}
	if e.file(t, "s") != original {
		t.Errorf("file = %q", e.file(t, "s"))
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestTagChangeRollbackReportsAChangedFile(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "unhealthy")
	path := filepath.Join(e.dirs["s"], "compose.yaml")
	e.onRun = func(_ context.Context, args []string) {
		if args[0] == "up" { // the operator edits the image line mid-update
			if err := os.WriteFile(path, []byte("services:\n  web:\n    image: web:9\n"), 0o644); err != nil {
				t.Error(err)
			}
		}
	}
	op, out := e.update(t, tagRequest(hash))
	if op.State != stacks.OpFailed || !strings.Contains(out, "compose file changed since the update; image restored, file not reverted") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	if !strings.Contains(e.file(t, "s"), "web:9") {
		t.Error("the operator's edit was overwritten")
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
	if got := e.results(t, "s")["web"]; got != ResultRollbackFailed {
		t.Errorf("result = %q", got)
	}
	if calls := e.composeCalls(); calls[len(calls)-1] != "-f OVERRIDE "+upArgs+"web" {
		t.Errorf("last call = %q", calls[len(calls)-1])
	}
}

func TestTagChangePullFailureRestoresTheFile(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "healthy")
	original := e.file(t, "s")
	e.pullErr["web"] = errors.New("boom")
	req := tagRequest(hash)
	req.AutoRollback = false
	e.update(t, req)
	if e.file(t, "s") != original {
		t.Errorf("file = %q", e.file(t, "s"))
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

func TestSecondActionOnABusyStackIsRefused(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.update(t, auto("s", "web"))
	release := make(chan struct{})
	if _, err := e.ops.Start("s", "pull", func(context.Context, func(string)) error { <-release; return nil }); err != nil {
		t.Fatal(err)
	}
	defer close(release)
	if _, err := e.svc.Start(context.Background(), auto("s", "web")); !errors.Is(err, stacks.ErrBusy) {
		t.Errorf("update err = %v", err)
	}
	if _, err := e.svc.Rollback(context.Background(), "s", "web"); !errors.Is(err, stacks.ErrBusy) {
		t.Errorf("rollback err = %v", err)
	}
}

func TestRefusalsBeforeStart(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	e.stack(t, "s", `services:
  web:
    image: web:1.0
  quiet:
    image: q:1
  muted:
    image: m:1
  pinned:
    image: p:1@sha256:0000000000000000000000000000000000000000000000000000000000000000
  built:
    build: ./x
  local:
    image: mine:1
  absent:
    image: abs:1
  variable:
    image: var:${V}
`)
	if err := os.WriteFile(filepath.Join(e.dirs["s"], ".env"), []byte("V=1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.deployed("web:1.0", "s", "web", "web", "none")
	e.deployed("q:1", "s", "quiet", "q", "none")
	e.deployed("m:1", "s", "muted", "m", "none")
	e.deployed("mine:1", "s", "local", "built-mine", "none")
	e.deployed("var:1.0", "s", "variable", "var", "none")
	e.remoteTags["docker.io/library/web"] = []string{"1.1"}
	e.remoteTags["docker.io/library/var"] = []string{"1.1"}
	e.store.SetPolicy(ctx, "s", "quiet", PolicyNotify)
	e.store.SetPolicy(ctx, "s", "muted", PolicyOff)
	e.check(t)
	_, hash, _ := (&fakeStacks{w: e.world, reg: e.reg}).Raw(ctx, "s")

	refused := func(err error) bool { var r *Refusal; return errors.As(err, &r) }
	bad := func(err error) bool { var r *BadRequest; return errors.As(err, &r) }
	target := func(service, tag, hash string) Request {
		return Request{Stack: "s", Hash: hash, Services: []Target{{service, tag}}}
	}
	cases := []struct {
		name string
		req  Request
		want func(error) bool
	}{
		{"unknown stack", Request{Stack: "nope"}, func(err error) bool { return errors.Is(err, stacks.ErrStackNotFound) }},
		{"unknown service", target("nope", "", ""), func(err error) bool { return errors.Is(err, ErrUnknownService) }},
		{"notify", target("quiet", "", ""), refused},
		{"off", target("muted", "", ""), refused},
		{"pinned", target("pinned", "", ""), refused},
		{"build only", target("built", "", ""), refused},
		{"local only", target("local", "", ""), refused},
		{"not deployed", target("absent", "", ""), refused},
		{"tag not offered", target("web", "9.9", hash), bad},
		{"variable image", target("variable", "1.1", hash), bad},
		{"no hash", target("web", "1.1", ""), bad},
		{"stale hash", target("web", "1.1", "stale"), func(err error) bool { return errors.Is(err, composefile.ErrConflict) }},
		{"named twice", Request{Stack: "s", Services: []Target{{Service: "web"}, {Service: "web"}}}, bad},
		{"nothing to update", Request{Stack: "s"}, refused},
	}
	for _, c := range cases {
		if _, err := e.svc.Start(ctx, c.req); err == nil || !c.want(err) {
			t.Errorf("%s: err = %v", c.name, err)
		}
	}
	e.down = true
	if _, err := e.svc.Start(ctx, target("web", "", "")); !errors.Is(err, engine.ErrUnavailable) {
		t.Errorf("docker down: err = %v", err)
	}
	e.down = false
	if err := os.WriteFile(filepath.Join(e.dirs["s"], "compose.override.yaml"), []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.Start(ctx, target("web", "", "")); !errors.Is(err, stacks.ErrStackUnavailable) {
		t.Errorf("override file: err = %v", err)
	}
}

func TestComposeVersionFloor(t *testing.T) {
	for version, ok := range map[string]bool{"v2.7.3": false, "2.8.0": true, "v2.40.1": true, "v5.1.1": true, "1.29.2": false, "dev": false} {
		err := checkComposeVersion(version)
		if (err == nil) != ok {
			t.Errorf("%s: err = %v", version, err)
		}
		if err != nil && (!strings.Contains(err.Error(), "v2.8.0") || !strings.Contains(err.Error(), version)) {
			t.Errorf("%s: message = %q", version, err)
		}
	}
}

func TestEventsAroundChecksAndUpdates(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	events, cancel := e.svc.Subscribe()
	defer cancel()
	next := func() Event {
		t.Helper()
		select {
		case ev := <-events:
			return ev
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
			return Event{}
		}
	}
	e.update(t, auto("s", "web"))
	first := next()
	if first.Checking {
		t.Errorf("event after an update = %+v", first)
	}
	if !e.svc.CheckNow("") {
		t.Fatal("check not started")
	}
	var last Event
	for range 2 {
		last = next()
		if !last.Checking {
			break
		}
	}
	if last.Checking || last.Seq <= first.Seq {
		t.Errorf("last = %+v after %+v", last, first)
	}
}

func TestRetainedImagesAndStackRemoval(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	one(t, e, "healthy")
	e.update(t, auto("s", "web"))
	got, err := e.svc.RetainedImages(ctx)
	if err != nil || len(got) != 1 || got[0].ID != (fakeImage{name: "old"}).imageID() || got[0].Stack != "s" || got[0].Service != "web" {
		t.Fatalf("retained = %+v, %v", got, err)
	}
	if err := e.svc.RemoveStack(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.svc.RetainedImages(ctx); len(got) != 0 {
		t.Errorf("retained after removal = %+v", got)
	}
	if !slices.Contains(e.recorded(), "rmi stackstead-rollback/s/web:previous") {
		t.Errorf("calls = %v", e.recorded())
	}
	e.store.db.Close()
	if _, err := e.svc.RetainedImages(ctx); err == nil {
		t.Error("a database failure must not read as no retained images")
	}
}

func TestRollbackRefNamesAreValidAndDistinct(t *testing.T) {
	a, b, c := rollbackRepo("p", "web"), rollbackRepo("p", "Web"), rollbackRepo("p-", "web..x")
	if a != "stackstead-rollback/p/web" || a == b {
		t.Errorf("repos = %q %q", a, b)
	}
	for _, r := range []string{a, b, c} {
		if repoOf(r) == r {
			t.Errorf("%q is not a valid repository", r)
		}
	}
}

func TestUpdateIgnoresTheClientsOrder(t *testing.T) {
	e := newEnv(t)
	two(t, e, "healthy", "healthy")
	e.update(t, auto("s", "web", "zdb")) // web depends on zdb
	expect(t, "compose", e.composeCalls(), []string{"pull -- zdb", upArgs + "zdb", "pull -- web", upArgs + "web"})
}

// A pull failure changes nothing, so it must not decide which image is kept.
func TestRollbackImageFollowsWhatTheServiceRanThroughPullFailures(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.update(t, auto("s", "web")) // old -> new
	e.pullErr["web"] = errors.New("boom")
	e.publish("web:1", "third", "unhealthy")
	e.update(t, auto("s", "web"))
	delete(e.pullErr, "web")
	req := auto("s", "web")
	req.AutoRollback = false
	e.update(t, req)
	if got := e.tagged("stackstead-rollback/s/web:previous"); got != "new" {
		t.Fatalf("rollback tag = %q, want the image that last worked", got)
	}
	// And a pull failure in between must not let the bad image replace it.
	e.pullErr["web"] = errors.New("boom")
	e.publish("web:1", "fourth", "unhealthy")
	e.update(t, req)
	delete(e.pullErr, "web")
	e.update(t, req)
	if got := e.tagged("stackstead-rollback/s/web:previous"); got != "new" {
		t.Fatalf("rollback tag = %q after another pull failure", got)
	}
}

func TestImageLineEditedBeforeTheStepIsNotUpdated(t *testing.T) {
	e := newEnv(t)
	two(t, e, "healthy", "healthy")
	path := filepath.Join(e.dirs["s"], "compose.yaml")
	e.onRun = func(_ context.Context, args []string) {
		if args[0] == "up" && args[len(args)-1] == "zdb" {
			_ = os.WriteFile(path, []byte("services:\n  web:\n    image: web:7\n    depends_on: [zdb]\n  zdb:\n    image: db:1\n"), 0o644)
		}
	}
	op, out := e.update(t, auto("s"))
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, "compose file changed") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"web-old"})
	if slices.Contains(e.composeCalls(), "pull -- web") {
		t.Error("pulled the edited image")
	}
}

// A broken credential helper lets the anonymous check pass and fails the pull.
func TestCredentialHelperFailureRecreatesNothing(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.update(t, auto("s", "web")) // old -> new, so there is a rollback tag
	e.publish("web:1", "third", "healthy")
	const message = "error getting credentials - err: exec: \"docker-credential-pass\": executable file not found in $PATH"
	e.pullErr["web"] = &composecli.ExitError{Code: 1, Output: message}
	before := len(e.composeCalls())
	op, out := e.update(t, auto("s", "web"))
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, message) {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "compose", e.composeCalls()[before:], []string{"pull -- web"})
	expect(t, "web", e.running("s", "web"), []string{"new"})
	if got := e.tagged("stackstead-rollback/s/web:previous"); got != "old" {
		t.Errorf("rollback tag = %q, want it where it was", got)
	}
}

// The UI diffs content against the current file and sends hash on to update.
func TestPreviewReturnsTheEditedFileAndTheCurrentHash(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "healthy")
	current := e.file(t, "s")
	content, got, err := e.svc.Preview(context.Background(), tagRequest(hash))
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.Replace(current, "web:1.0", "web:1.1", 1); string(content) != want {
		t.Errorf("content = %q, want %q", content, want)
	}
	if got != composefile.Hash([]byte(current)) {
		t.Errorf("hash = %q is not the current file's", got)
	}
	if e.file(t, "s") != current {
		t.Error("preview wrote the file")
	}
	if len(e.composeCalls()) != 0 {
		t.Errorf("preview ran %v", e.composeCalls())
	}
}

// `compose pull` skips a service whose policy is satisfied by the local image,
// which would report "unchanged" for every update of it.
func TestUpdatePullsWhateverThePullPolicySays(t *testing.T) {
	for _, policy := range []string{"missing", "if_not_present", "never", "build"} {
		e := newEnv(t)
		e.stack(t, "s", "services:\n  web:\n    image: web:1\n    pull_policy: "+policy+"\n")
		e.deployed("web:1", "s", "web", "old", "healthy")
		e.publish("web:1", "new", "healthy")
		e.check(t)
		op, out := e.update(t, auto("s", "web"))
		if op.State != stacks.OpSucceeded || !slices.Equal(e.running("s", "web"), []string{"new"}) {
			t.Errorf("%s: runs %v, op = %+v\n%s", policy, e.running("s", "web"), op, out)
		}
	}
}

// A tag change after a failed update keeps the older good image, so the rollback
// must also go back to the tag that image belongs to.
func TestTagChangeAfterAFailedUpdateRollsBackToTheGoodTag(t *testing.T) {
	for _, automatic := range []bool{true, false} {
		e := newEnv(t)
		hash := tagChange(t, e, "unhealthy")
		original := e.file(t, "s")
		req := tagRequest(hash)
		req.AutoRollback = false
		e.update(t, req) // 1.0 -> 1.1, broken, kept
		e.publish("web:1.2", "newest", "unhealthy")
		e.remoteTags["docker.io/library/web"] = []string{"1.0", "1.1", "1.2"}
		e.clock.Advance(time.Hour)
		e.check(t)
		req = tagRequest(composefile.Hash([]byte(e.file(t, "s"))))
		req.Services[0].Tag = "1.2"
		req.AutoRollback = automatic
		_, out := e.update(t, req)
		if !automatic {
			var op stacks.Operation
			if op, out = e.rollback(t, "s", "web"); op.State != stacks.OpSucceeded {
				t.Errorf("rollback = %+v\n%s", op, out)
			}
		}
		expect(t, "web", e.running("s", "web"), []string{"old"})
		if e.file(t, "s") != original {
			t.Errorf("automatic %v: file = %q\n%s", automatic, e.file(t, "s"), out)
		}
		if got := e.tagged("web:1.1"); got != "new" {
			t.Errorf("automatic %v: web:1.1 now points at %q", automatic, got)
		}
	}
}

func TestTagChangeAfterAFailedRebuildRollsBackTheFile(t *testing.T) {
	e := newEnv(t)
	tagChange(t, e, "unhealthy")
	original := e.file(t, "s")
	e.publish("web:1.0", "bad rebuild", "unhealthy")
	req := auto("s", "web")
	req.AutoRollback = false
	e.update(t, req) // same tag, broken, kept
	req = tagRequest(composefile.Hash([]byte(original)))
	req.AutoRollback = false
	e.update(t, req)
	if op, out := e.rollback(t, "s", "web"); op.State != stacks.OpSucceeded {
		t.Errorf("rollback = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
	if e.file(t, "s") != original {
		t.Errorf("file = %q", e.file(t, "s"))
	}
}

// A pull that moved a tag is undone when nothing was recreated from it: another
// service may be using that tag.
func TestAbandonedTagChangePutsThePulledTagBack(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "healthy")
	e.pulled("web:1.1", e.build("web:1.1", "used elsewhere", "healthy"))
	ids := make(chan string, 1)
	e.onRun = func(_ context.Context, args []string) {
		if args[0] == "pull" {
			e.mu.Lock()
			e.tags["docker.io/library/web:1.1"] = (fakeImage{name: "new"}).imageID()
			e.local[(fakeImage{name: "new"}).imageID()] = true
			e.mu.Unlock()
			_ = e.ops.Cancel(<-ids)
		}
	}
	op, err := e.svc.Start(context.Background(), tagRequest(hash))
	if err != nil {
		t.Fatal(err)
	}
	ids <- op.ID
	_, out := e.wait(t, op)
	if got := e.tagged("web:1.1"); got != "used elsewhere" {
		t.Errorf("web:1.1 points at %q\n%s", got, out)
	}
}

// A container in another service's network namespace is cut off when that
// service's container is replaced, so it is recreated too, on the image it runs.
func TestServicesSharingANamespaceAreRecreatedToo(t *testing.T) {
	for _, health := range []string{"healthy", "unhealthy"} {
		e := newEnv(t)
		e.stack(t, "s", "services:\n  vpn:\n    image: vpn:1\n  app:\n    image: app:1\n    network_mode: service:vpn\n  idle:\n    image: app:1\n    network_mode: service:vpn\n")
		e.deployed("vpn:1", "s", "vpn", "vpn-old", "healthy")
		e.deployed("app:1", "s", "app", "app-old", "healthy")
		e.pulled("app:1", e.build("app:1", "app-new", "healthy")) // moved by someone's pull
		e.publish("vpn:1", "vpn-new", health)
		e.check(t)
		op, out := e.update(t, auto("s", "vpn"))
		pinned := "-f OVERRIDE up -d --no-deps --no-build --pull never --force-recreate -- app"
		want := []string{"pull -- vpn", upArgs + "vpn", pinned}
		if health == "unhealthy" {
			want = append(want, upArgs+"vpn", pinned)
		} else if op.State != stacks.OpSucceeded {
			t.Errorf("op = %+v\n%s", op, out)
		}
		expect(t, health, e.composeCalls(), want)
		expect(t, "app", e.running("s", "app"), []string{"app-old"})
		expect(t, "idle", e.running("s", "idle"), nil)
	}
}

// Most images have no healthcheck, and a broken one usually crashes within
// seconds of a start that looked fine.
func TestCrashLoopWithoutAHealthcheckIsRolledBack(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  web:\n    image: web:1\n")
	e.deployed("web:1", "s", "web", "old", "none")
	e.publish("web:1", "new", "loops")
	e.check(t)
	op, out := e.update(t, auto("s", "web"))
	if op.State != stacks.OpFailed || !strings.Contains(op.Error, "restarting") {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"old"})
}

// A migration or setup job is supposed to end. It must not undo the update of
// the services that ran before it.
func TestAJobThatFinishesAgainIsUpdated(t *testing.T) {
	for health, want := range map[string]string{"finishes": ResultUpdated, "exits": ResultRolledBack} {
		e := newEnv(t)
		e.stack(t, "s", "services:\n  migrate:\n    image: job:1\n")
		e.deployed("job:1", "s", "migrate", "old", "finishes")
		e.publish("job:1", "new", health)
		e.check(t)
		_, out := e.update(t, auto("s", "migrate"))
		if got := e.results(t, "s")["migrate"]; got != want {
			t.Errorf("%s: result = %q, want %q\n%s", health, got, want, out)
		}
	}
}

func TestAServiceThatRanAndNowFinishesIsRolledBack(t *testing.T) {
	e := newEnv(t)
	one(t, e, "finishes")
	e.update(t, auto("s", "web"))
	if got := e.results(t, "s")["web"]; got != ResultRolledBack {
		t.Errorf("result = %q", got)
	}
}

func TestAFailedJobCanBeRolledBackByHand(t *testing.T) {
	e := newEnv(t)
	e.stack(t, "s", "services:\n  migrate:\n    image: job:1\n")
	e.deployed("job:1", "s", "migrate", "old", "finishes")
	e.publish("job:1", "new", "exits")
	e.check(t)
	req := auto("s", "migrate")
	req.AutoRollback = false
	e.update(t, req)
	if op, out := e.rollback(t, "s", "migrate"); op.State != stacks.OpSucceeded {
		t.Errorf("op = %+v\n%s", op, out)
	}
}

// The server was killed between writing the new tag and recreating: the next Up
// would switch to it, so there must be a way to put the file back.
func TestInterruptedTagChangeCanBeRolledBack(t *testing.T) {
	e := newEnv(t)
	hash := tagChange(t, e, "healthy")
	original := e.file(t, "s")
	old := fakeImage{name: "old"}
	row := Rollback{Stack: "s", Service: "web", ImageID: old.imageID(), Ref: "web:1.0", Tag: "1.0",
		RollbackRef: "stackstead-rollback/s/web:previous", PrevImage: "web:1.0", NewImage: "web:1.1", CreatedAt: t0}
	if err := e.store.SaveRollback(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	if e.item(t, "s", "web").Rollback.Available {
		t.Error("rollback offered although nothing changed")
	}
	if _, err := e.svc.writeImage(context.Background(), "s", "web", "web:1.1", hash); err != nil {
		t.Fatal(err)
	}
	if !e.item(t, "s", "web").Rollback.Available {
		t.Error("rollback not offered")
	}
	if op, out := e.rollback(t, "s", "web"); op.State != stacks.OpSucceeded {
		t.Fatalf("op = %+v\n%s", op, out)
	}
	if e.file(t, "s") != original {
		t.Errorf("file = %q", e.file(t, "s"))
	}
}

// The resolved image can come from a file the stack extends or includes, which
// the cached configuration does not notice.
func TestAnImageChangedInAnExtendedFileIsNoticed(t *testing.T) {
	e := newEnv(t)
	one(t, e, "healthy")
	e.extended["web"] = "web:2"
	e.publish("web:2", "two", "healthy")
	op, out := e.update(t, auto("s", "web"))
	if op.State != stacks.OpSucceeded || e.results(t, "s")["web"] != ResultUpdated {
		t.Errorf("op = %+v\n%s", op, out)
	}
	expect(t, "web", e.running("s", "web"), []string{"two"})
	e.extended["web"] = "web:3"
	e.publish("web:3", "three", "healthy")
	e.check(t)
	if got := e.item(t, "s", "web").Image; got != "docker.io/library/web:3" {
		t.Errorf("image = %q", got)
	}
}
