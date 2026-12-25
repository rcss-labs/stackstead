package imageupdate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/rcss-labs/stackstead/internal/composefile"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/stacks"
	"github.com/rcss-labs/stackstead/internal/store"
)

func id(name string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(name))) }

// fakeImage is one build; health decides how its containers behave:
// "healthy", "unhealthy", "starting", "none" (no healthcheck), "exits" (code 1),
// "finishes" (code 0) or "loops" (running at first, then restarted by Docker).
type fakeImage struct {
	name, repo, health string
	created            time.Time
	labels             map[string]string
}

func (i fakeImage) imageID() string { return id("image " + i.name) }
func (i fakeImage) digest() string  { return id("manifest " + i.name) }
func (i fakeImage) index() string   { return id("index " + i.name) }

type fakeContainer struct {
	id, project, service, imageID string
}

// world fakes the Docker engine, compose and a registry over one shared state.
type world struct {
	t  *testing.T
	mu sync.Mutex

	images     map[string]fakeImage // by image ID, every build ever made
	local      map[string]bool      // image IDs present on the host
	tags       map[string]string    // local reference -> image ID
	remote     map[string]string    // reference -> image ID the registry serves
	remoteTags map[string][]string  // repository -> tags
	extended   map[string]string    // service -> image a file it extends sets
	containers []fakeContainer
	next       int

	calls   []string // compose runs and engine writes, in order
	regLog  []string // registry requests
	version string
	down    bool // docker unreachable
	// containerd mimics that image store: an image's ID is its repository
	// digest, recorded only for the names that point at it now.
	containerd bool
	restarts   int
	looks      map[string]int // inspections by container

	registryErr map[string]error // by reference
	pullErr     map[string]error // by service
	upErr       map[string]error // by service; consumed once
	onRun       func(ctx context.Context, args []string)
	onInspect   func(service, image string)
}

func newWorld(t *testing.T) *world {
	return &world{t: t, looks: map[string]int{}, extended: map[string]string{}, images: map[string]fakeImage{}, local: map[string]bool{}, tags: map[string]string{},
		remote: map[string]string{}, remoteTags: map[string][]string{}, version: "2.40.1",
		registryErr: map[string]error{}, pullErr: map[string]error{}, upErr: map[string]error{}}
}

func normalized(ref string) string {
	r, err := regclient.ParseReference(ref)
	if err != nil {
		return ref
	}
	return r.String()
}

func repoOf(ref string) string {
	r, err := regclient.ParseReference(ref)
	if err != nil {
		return ref
	}
	return r.Registry + "/" + r.Repository
}

// build registers an image under the reference's repository.
func (w *world) build(ref, name, health string) fakeImage {
	w.mu.Lock()
	defer w.mu.Unlock()
	img := fakeImage{name: name, repo: repoOf(ref), health: health,
		created: t0.Add(time.Duration(len(w.images)) * time.Hour),
		labels:  map[string]string{"org.opencontainers.image.version": name}}
	w.images[img.imageID()] = img
	return img
}

// pulled puts an image on the host under ref.
func (w *world) pulled(ref string, img fakeImage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.local[img.imageID()] = true
	w.tags[normalized(ref)] = img.imageID()
}

// push makes the registry serve img at ref.
func (w *world) push(ref string, img fakeImage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.remote[normalized(ref)] = img.imageID()
}

func (w *world) run(project, service string, img fakeImage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.next++
	w.local[img.imageID()] = true
	w.containers = append(w.containers, fakeContainer{id: fmt.Sprintf("c%d", w.next), project: project, service: service, imageID: img.imageID()})
}

func (w *world) running(project, service string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, c := range w.containers {
		if c.project == project && c.service == service {
			out = append(out, w.images[c.imageID].name)
		}
	}
	return out
}

func (w *world) tagged(ref string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.images[w.tags[normalized(ref)]].name
}

func (w *world) record(format string, args ...any) {
	w.calls = append(w.calls, fmt.Sprintf(format, args...))
}

func (w *world) recorded() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.calls)
}

func (w *world) requests() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.regLog)
}

// Engine.

func (w *world) unavailable() error {
	if w.down {
		return fmt.Errorf("%w: down", engine.ErrUnavailable)
	}
	return nil
}

func (w *world) Ping(context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.unavailable()
}

func (w *world) Containers(context.Context) ([]engine.Container, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.unavailable(); err != nil {
		return nil, err
	}
	var out []engine.Container
	for _, c := range w.containers {
		out = append(out, engine.Container{ID: c.id, Name: c.id, ImageID: c.imageID, State: "running",
			Labels: map[string]string{"com.docker.compose.project": c.project, "com.docker.compose.service": c.service}})
	}
	return out, nil
}

func (w *world) InspectContainer(ctx context.Context, cid string) (engine.ContainerInspect, error) {
	w.mu.Lock()
	var found *fakeContainer
	for i := range w.containers {
		if w.containers[i].id == cid {
			c := w.containers[i]
			found = &c
		}
	}
	hook := w.onInspect
	var name string
	if found != nil {
		name = w.images[found.imageID].name
	}
	w.mu.Unlock()
	if found == nil {
		return engine.ContainerInspect{}, engine.ErrNotFound
	}
	if hook != nil {
		hook(found.service, name)
	}
	if err := ctx.Err(); err != nil {
		return engine.ContainerInspect{}, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	out := engine.ContainerInspect{ID: cid, ImageID: found.imageID, State: "running", Status: "running", Running: true, Health: "none"}
	switch h := w.images[found.imageID].health; h {
	case "healthy", "unhealthy", "starting":
		out.Health = h
		out.Healthcheck = &engine.HealthConfig{Interval: 10 * time.Second, Timeout: 5 * time.Second, Retries: 2}
	case "restarts": // running between crashes
		w.restarts++
		out.RestartCount = w.restarts
		out.Health, out.Healthcheck = "starting", &engine.HealthConfig{Interval: 10 * time.Second, Timeout: 5 * time.Second, Retries: 2}
	case "loops":
		w.looks[cid]++
		out.RestartCount = w.looks[cid] - 1
	case "finishes":
		out.State, out.Status, out.Running = "exited", "exited", false
	case "exits":
		out.State, out.Status, out.Running, out.ExitCode = "exited", "exited", false, 1
	}
	return out, nil
}

func (w *world) InspectImage(_ context.Context, ref string) (engine.ImageInspect, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.unavailable(); err != nil {
		return engine.ImageInspect{}, err
	}
	iid := ref
	if !strings.HasPrefix(ref, "sha256:") {
		iid = w.tags[normalized(ref)]
	}
	if !w.local[iid] {
		return engine.ImageInspect{}, engine.ErrImageNotFound
	}
	img := w.images[iid]
	out := engine.ImageInspect{}
	out.ID, out.Created, out.Labels = iid, img.created, img.labels
	if !strings.HasPrefix(img.name, "built-") {
		out.RepoDigests = []string{img.repo + "@" + img.digest()}
	}
	if w.containerd {
		out.RepoDigests = nil
		for name, target := range w.tags {
			if target == iid {
				out.RepoDigests = append(out.RepoDigests, repoOf(name)+"@"+iid)
			}
		}
	}
	return out, nil
}

func (w *world) TagImage(_ context.Context, source, repo, tag string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !strings.HasPrefix(source, "sha256:") {
		source = w.tags[normalized(source)]
	}
	if !w.local[source] {
		return engine.ErrImageNotFound
	}
	w.tags[normalized(repo+":"+tag)] = source
	w.record("tag %s %s:%s", w.images[source].name, repo, tag)
	return nil
}

func (w *world) RemoveImage(_ context.Context, ref string) (engine.ImageDeleteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.record("rmi %s", ref)
	delete(w.tags, normalized(ref))
	return engine.ImageDeleteResult{}, nil
}

func (w *world) RegistryConfig(context.Context) (engine.RegistryConfig, error) {
	return engine.RegistryConfig{Platform: "linux/amd64"}, nil
}

// prune removes an image from the host, as `docker image prune -a` would.
func (w *world) prune(img fakeImage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.local, img.imageID())
	for ref, iid := range w.tags {
		if iid == img.imageID() {
			delete(w.tags, ref)
		}
	}
}

// Compose.

type composeDoc struct {
	Name     string `yaml:"name"`
	Services map[string]struct {
		Image     string   `yaml:"image"`
		Build     string   `yaml:"build"`
		DependsOn []string `yaml:"depends_on"`

		PullPolicy  string `yaml:"pull_policy"`
		NetworkMode string `yaml:"network_mode"`
	} `yaml:"services"`
}

func readDoc(file string) (composeDoc, error) {
	var doc composeDoc
	data, err := os.ReadFile(file)
	if err != nil {
		return doc, err
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return doc, err
	}
	env, _ := os.ReadFile(filepath.Join(filepath.Dir(file), ".env"))
	for _, line := range strings.Split(string(env), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			for name, svc := range doc.Services {
				svc.Image = strings.ReplaceAll(svc.Image, "${"+k+"}", v)
				doc.Services[name] = svc
			}
		}
	}
	if doc.Name == "" {
		doc.Name = filepath.Base(filepath.Dir(file))
	}
	return doc, nil
}

func (w *world) Version(context.Context) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.version, nil
}

func (w *world) ConfigJSON(_ context.Context, file string) ([]byte, error) {
	doc, err := readDoc(file)
	if err != nil {
		return nil, err
	}
	services := map[string]any{}
	for name, s := range doc.Services {
		out := map[string]any{}
		if image := w.extended[name]; image != "" {
			s.Image = image
		}
		if s.Image != "" {
			out["image"] = s.Image
		}
		if s.Build != "" {
			out["build"] = map[string]any{"context": s.Build}
		}
		if s.PullPolicy != "" {
			out["pull_policy"] = s.PullPolicy
		}
		deps := map[string]any{}
		if s.NetworkMode != "" {
			out["network_mode"] = s.NetworkMode
			if target, ok := strings.CutPrefix(s.NetworkMode, "service:"); ok {
				deps[target] = map[string]any{} // compose adds the dependency itself
			}
		}
		for _, d := range s.DependsOn {
			deps[d] = map[string]any{}
		}
		out["depends_on"] = deps
		services[name] = out
	}
	return json.Marshal(map[string]any{"name": doc.Name, "services": services})
}

// Run records the arguments and applies pull and up to the fake host. A leading
// "-f <override>" is recorded as "-f OVERRIDE".
func (w *world) Run(ctx context.Context, file string, args []string, _ func(string)) error {
	var override composeDoc
	rest := args
	recorded := slices.Clone(args)
	if len(rest) > 1 && rest[0] == "-f" {
		var err error
		if override, err = readDoc(rest[1]); err != nil {
			return err
		}
		rest = rest[2:]
		recorded[1] = "OVERRIDE"
	}
	w.mu.Lock()
	w.record("compose %s", strings.Join(recorded, " "))
	hook := w.onRun
	w.mu.Unlock()
	if hook != nil {
		hook(ctx, args)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	doc, err := readDoc(file)
	if err != nil {
		return err
	}
	service := rest[len(rest)-1]
	image, pullPolicy := doc.Services[service].Image, doc.Services[service].PullPolicy
	if extended := w.extended[service]; extended != "" {
		image = extended
	}
	if o, ok := override.Services[service]; ok {
		if o.Image != "" {
			image = o.Image
		}
		if o.PullPolicy != "" {
			pullPolicy = o.PullPolicy
		}
	}
	ref := normalized(image)
	w.mu.Lock()
	defer w.mu.Unlock()
	switch rest[0] {
	case "pull":
		switch _, present := w.tags[ref]; pullPolicy {
		case "never", "build":
			return nil // "Skipped"
		case "missing", "if_not_present":
			if present {
				return nil // "Skipped - Image is already present locally"
			}
		}
		if err := w.pullErr[service]; err != nil {
			return err
		}
		if _, digest, ok := strings.Cut(image, "@"); ok { // a re-pull by digest
			for iid, img := range w.images {
				if img.digest() == digest {
					w.local[iid], w.tags[ref] = true, iid
					return nil
				}
			}
			return errors.New("manifest unknown")
		}
		if iid, ok := w.remote[ref]; ok {
			w.local[iid] = true
			w.tags[ref] = iid
		}
	case "up":
		iid := w.tags[ref]
		if strings.HasPrefix(image, "sha256:") {
			iid = image
		}
		if !w.local[iid] {
			return fmt.Errorf("no such image: %s", image)
		}
		n := 0
		w.containers = slices.DeleteFunc(w.containers, func(c fakeContainer) bool {
			match := c.project == doc.Name && c.service == service
			if match {
				n++
			}
			return match
		})
		if err := w.upErr[service]; err != nil {
			delete(w.upErr, service)
			return err // the old container is gone and no new one was created
		}
		for _, a := range rest {
			if v, ok := strings.CutPrefix(a, service+"="); ok {
				fmt.Sscan(v, &n)
			}
		}
		for range max(n, 1) {
			w.next++
			w.containers = append(w.containers, fakeContainer{id: fmt.Sprintf("c%d", w.next), project: doc.Name, service: service, imageID: iid})
		}
	}
	return nil
}

// Registry.

func (w *world) HeadDigest(_ context.Context, ref regclient.Reference) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.regLog = append(w.regLog, "HEAD "+ref.String())
	if err := w.registryErr[ref.String()]; err != nil {
		return "", err
	}
	iid, ok := w.remote[ref.String()]
	if !ok {
		return "", &regclient.Error{Kind: regclient.KindNotFound, Msg: "manifest unknown"}
	}
	if w.containerd {
		return iid, nil
	}
	return w.images[iid].index(), nil
}

func (w *world) Manifest(_ context.Context, ref regclient.Reference, _ regclient.Platform) (regclient.Manifest, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.regLog = append(w.regLog, "GET "+ref.String())
	img := w.images[w.remote[ref.String()]]
	return regclient.Manifest{Digest: img.index(), PlatformDigest: img.digest(), ConfigDigest: img.imageID()}, nil
}

func (w *world) ImageConfig(_ context.Context, ref regclient.Reference, digest string) (regclient.ImageConfig, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.regLog = append(w.regLog, "BLOB "+ref.String())
	for _, img := range w.images {
		if img.imageID() == digest {
			return regclient.ImageConfig{Created: img.created, Labels: img.labels}, nil
		}
	}
	return regclient.ImageConfig{}, errors.New("no blob")
}

func (w *world) Tags(_ context.Context, ref regclient.Reference) ([]string, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	repo := ref.Registry + "/" + ref.Repository
	w.regLog = append(w.regLog, "TAGS "+repo)
	return w.remoteTags[repo], false, nil
}

// fakeStacks is the stack service over real files and a real registry table.
type fakeStacks struct {
	w   *world
	reg *stacks.Registry
}

func (f *fakeStacks) path(ctx context.Context, name string) (string, error) {
	e, err := f.reg.Get(ctx, name)
	return e.ComposePath, err
}

func (f *fakeStacks) Raw(ctx context.Context, name string) ([]byte, string, error) {
	path, err := f.path(ctx, name)
	if err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(path)
	return data, composefile.Hash(data), err
}

func (f *fakeStacks) Lifecycle(ctx context.Context, name string) (stacks.Entry, error) {
	e, err := f.reg.Get(ctx, name)
	if err != nil {
		return e, err
	}
	if err := stacks.RefuseOverrides(e.ComposePath); err != nil {
		return e, err
	}
	return e, f.w.Ping(ctx)
}

func (f *fakeStacks) UpdateService(ctx context.Context, name, service string, cfg composefile.ServiceConfig, hash string, _ *stacks.DockerfileWrite) (stacks.EditResult, error) {
	data, current, err := f.Raw(ctx, name)
	if err != nil {
		return stacks.EditResult{}, err
	}
	if current != hash {
		return stacks.EditResult{}, composefile.ErrConflict
	}
	file, err := composefile.Parse(data)
	if err != nil {
		return stacks.EditResult{}, err
	}
	edited, err := file.UpdateService(service, cfg)
	if err != nil {
		return stacks.EditResult{}, err
	}
	path, err := f.path(ctx, name)
	if err != nil {
		return stacks.EditResult{}, err
	}
	f.w.mu.Lock()
	f.w.record("edit %s %s %s", name, service, cfg.Image)
	f.w.mu.Unlock()
	return stacks.EditResult{Hash: composefile.Hash(edited.Bytes())}, os.WriteFile(path, edited.Bytes(), 0o644)
}

// testClock advances whenever something waits on it, so gates run instantly.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func (c *testClock) After(d time.Duration) <-chan time.Time {
	c.Advance(d)
	ch := make(chan time.Time, 1)
	ch <- c.Now()
	return ch
}

type env struct {
	*world
	svc   *Service
	store *Store
	ops   *stacks.Ops
	reg   *stacks.Registry
	clock *testClock
	dirs  map[string]string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "s.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	w := newWorld(t)
	clock := &testClock{now: t0.Add(1000 * time.Hour)}
	reg := stacks.NewRegistry(db, clock.Now)
	ops := stacks.NewOps(0, clock.Now)
	st := NewStore(db)
	svc := New(Config{Store: st, Registry: w, Engine: w, Compose: w, Stacks: &fakeStacks{w: w, reg: reg}, Entries: reg, Ops: ops,
		Now: clock.Now, After: clock.After, Log: slog.New(slog.NewTextHandler(io.Discard, nil))})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ops.Shutdown(ctx)
		svc.Close()
	})
	return &env{world: w, svc: svc, store: st, ops: ops, reg: reg, clock: clock, dirs: map[string]string{}}
}

// stack registers a stack whose compose file is yaml.
func (e *env) stack(t *testing.T, name, yaml string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "compose.yaml")
	if err := os.WriteFile(path, []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.reg.Add(context.Background(), stacks.Entry{Name: name, ComposePath: path, Origin: stacks.OriginManaged, Project: name}); err != nil {
		t.Fatal(err)
	}
	e.dirs[name] = dir
	return path
}

func (e *env) file(t *testing.T, stack string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(e.dirs[stack], "compose.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// deployed makes a service that runs build "name" of ref, with the same build
// on the registry.
func (e *env) deployed(ref, project, service, name, health string) fakeImage {
	img := e.build(ref, name, health)
	e.pulled(ref, img)
	e.push(ref, img)
	e.run(project, service, img)
	return img
}

// publish builds a new image and serves it at ref.
func (e *env) publish(ref, name, health string) fakeImage {
	img := e.build(ref, name, health)
	e.push(ref, img)
	return img
}
