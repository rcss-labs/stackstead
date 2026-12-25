package imageupdate

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/rcss-labs/stackstead/internal/composefile"
	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/imageref"
	"github.com/rcss-labs/stackstead/internal/regclient"
	"github.com/rcss-labs/stackstead/internal/stacks"
	"github.com/rcss-labs/stackstead/internal/state"
)

const (
	oneoffLabel  = "com.docker.compose.oneoff"
	projectLabel = "com.docker.compose.project" // on images: the project compose built it for
)

// Registry is what the checker asks registries; *regclient.Client satisfies it.
type Registry interface {
	HeadDigest(ctx context.Context, ref regclient.Reference) (string, error)
	Manifest(ctx context.Context, ref regclient.Reference, platform regclient.Platform) (regclient.Manifest, error)
	Tags(ctx context.Context, ref regclient.Reference) ([]string, bool, error)
	ImageConfig(ctx context.Context, ref regclient.Reference, digest string) (regclient.ImageConfig, error)
}

// Engine is the Docker API as this package uses it; *engine.Client satisfies it.
type Engine interface {
	Ping(ctx context.Context) error
	Containers(ctx context.Context) ([]engine.Container, error)
	InspectContainer(ctx context.Context, id string) (engine.ContainerInspect, error)
	InspectImage(ctx context.Context, ref string) (engine.ImageInspect, error)
	TagImage(ctx context.Context, source, repo, tag string) error
	RemoveImage(ctx context.Context, ref string) (engine.ImageDeleteResult, error)
	RegistryConfig(ctx context.Context) (engine.RegistryConfig, error)
}

// Compose is the docker compose CLI; *composecli.Runner satisfies it.
type Compose interface {
	Version(ctx context.Context) (string, error)
	ConfigJSON(ctx context.Context, file string) ([]byte, error)
	Run(ctx context.Context, file string, args []string, out func(string)) error
}

// Stacks is the stack service; *stacks.Service satisfies it.
type Stacks interface {
	Raw(ctx context.Context, name string) ([]byte, string, error)
	Lifecycle(ctx context.Context, name string) (stacks.Entry, error)
	UpdateService(ctx context.Context, stack, service string, cfg composefile.ServiceConfig, hash string, df *stacks.DockerfileWrite) (stacks.EditResult, error)
}

// Entries lists the registered stacks; *stacks.Registry satisfies it.
type Entries interface {
	List(ctx context.Context) ([]stacks.Entry, error)
	Get(ctx context.Context, name string) (stacks.Entry, error)
}

// Config wires a Service. Changes may be nil: the health gate then polls only.
type Config struct {
	Store    *Store
	Registry Registry
	Engine   Engine
	Compose  Compose
	Stacks   Stacks
	Entries  Entries
	Ops      *stacks.Ops
	Changes  func() (<-chan state.Change, func())
	// Refresh brings the shared container state up to date before a run ends; may be nil.
	Refresh func(ctx context.Context) error
	Log     *slog.Logger
	Now     func() time.Time
	After   func(time.Duration) <-chan time.Time
}

// Service is the image update centre.
type Service struct {
	cfg Config

	ctx    context.Context // bounds checks; ended by Close
	cancel context.CancelFunc
	checks sync.WaitGroup

	mu       sync.Mutex
	running  bool
	scope    string // stack of the running check; "" = all
	pending  *string
	nextRun  time.Time
	seq      uint64
	subs     map[chan Event]struct{}
	kick     chan struct{}
	configs  map[string]cachedConfig
	refLocks map[string]chan struct{}
}

func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.After == nil {
		cfg.After = time.After
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{cfg: cfg, ctx: ctx, cancel: cancel, subs: map[chan Event]struct{}{}, kick: make(chan struct{}, 1),
		configs: map[string]cachedConfig{}, refLocks: map[string]chan struct{}{}}
	if cfg.Ops != nil {
		cfg.Ops.OnFinish(func(op stacks.Operation) {
			if op.Action == ActionUpdate || op.Action == ActionRollback {
				s.publish()
			}
		})
	}
	return s
}

// Close stops running checks and waits for them.
func (s *Service) Close() {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.checks.Wait()
}

// Event tells clients to refetch.
type Event struct {
	Checking bool   `json:"checking"`
	Seq      uint64 `json:"seq"`
}

// Subscribe delivers events; a slow reader gets the latest one only.
func (s *Service) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 1)
	s.mu.Lock()
	s.subs[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.subs, ch)
		s.mu.Unlock()
	}
}

func (s *Service) publish() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	ev := Event{Checking: s.running, Seq: s.seq}
	for ch := range s.subs {
		select {
		case <-ch:
		default:
		}
		ch <- ev // only publish writes, under the lock, so there is room
	}
}

// ---- what a stack's compose file says ----

type svcInfo struct {
	name       string
	image      string // resolved, as compose sees it
	literal    string // the image: text in the file
	editable   bool   // a tag change can be written to the file
	build      bool
	healthy    bool // the compose file declares a healthcheck
	dependsOn  []string
	joins      []string // services whose network, IPC or PID namespace it uses
	pullPolicy string
	ref        regclient.Reference
	refErr     error
}

type stackInfo struct {
	entry     stacks.Entry
	project   string
	hash      string
	overrides bool
	services  []svcInfo
}

func (i stackInfo) service(name string) (svcInfo, bool) {
	for _, svc := range i.services {
		if svc.name == name {
			return svc, true
		}
	}
	return svcInfo{}, false
}

type resolvedConfig struct {
	Name     string `json:"name"`
	Services map[string]struct {
		Image       string          `json:"image"`
		Build       json.RawMessage `json:"build"`
		DependsOn   map[string]any  `json:"depends_on"`
		PullPolicy  string          `json:"pull_policy"`
		NetworkMode string          `json:"network_mode"`
		IPC         string          `json:"ipc"`
		PID         string          `json:"pid"`
		Healthcheck *struct {
			Test    any  `json:"test"`
			Disable bool `json:"disable"`
		} `json:"healthcheck"`
	} `json:"services"`
}

type cachedConfig struct {
	key    [32]byte
	config resolvedConfig
}

// resolve runs `compose config` unless the compose file and .env are unchanged.
// Only the fields of resolvedConfig are kept: the output holds secrets.
func (s *Service) resolve(ctx context.Context, path string, data []byte) (resolvedConfig, error) {
	env, err := os.ReadFile(filepath.Join(filepath.Dir(path), ".env"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return resolvedConfig{}, fmt.Errorf("read .env: %w", err)
	}
	a, b := sha256.Sum256(data), sha256.Sum256(env)
	key := sha256.Sum256(append(a[:], b[:]...))
	s.mu.Lock()
	cached, ok := s.configs[path]
	s.mu.Unlock()
	if ok && cached.key == key {
		return cached.config, nil
	}
	raw, err := s.cfg.Compose.ConfigJSON(ctx, path)
	if err != nil {
		return resolvedConfig{}, err
	}
	var out resolvedConfig
	if err := json.Unmarshal(raw, &out); err != nil {
		return resolvedConfig{}, fmt.Errorf("parse compose config: %w", err)
	}
	s.mu.Lock()
	s.configs[path] = cachedConfig{key: key, config: out}
	s.mu.Unlock()
	return out, nil
}

// loadFresh is loadStack without the cached configuration, which misses changes
// to files the compose file extends or includes. Checks and updates use it.
func (s *Service) loadFresh(ctx context.Context, e stacks.Entry) (stackInfo, error) {
	s.forget(e.ComposePath)
	return s.loadStack(ctx, e)
}

func (s *Service) forget(path string) {
	s.mu.Lock()
	delete(s.configs, path)
	s.mu.Unlock()
}

// loadStack reads one stack's services, sorted by name.
func (s *Service) loadStack(ctx context.Context, e stacks.Entry) (stackInfo, error) {
	data, hash, err := s.cfg.Stacks.Raw(ctx, e.Name)
	if err != nil {
		return stackInfo{}, err
	}
	config, err := s.resolve(ctx, e.ComposePath, data)
	if err != nil {
		return stackInfo{}, err
	}
	// A file the form editor cannot parse still gets checked; only tag
	// changes are unavailable for it.
	file, fileErr := composefile.Parse(data)
	info := stackInfo{entry: e, project: config.Name, hash: hash, overrides: stacks.RefuseOverrides(e.ComposePath) != nil}
	if info.project == "" {
		info.project = e.Project
	}
	for name, c := range config.Services {
		svc := svcInfo{name: name, image: c.Image, pullPolicy: c.PullPolicy, build: len(c.Build) > 0 && string(c.Build) != "null"}
		svc.healthy = c.Healthcheck != nil && !c.Healthcheck.Disable && c.Healthcheck.Test != nil
		for dep := range c.DependsOn {
			svc.dependsOn = append(svc.dependsOn, dep)
		}
		slices.Sort(svc.dependsOn)
		for _, mode := range []string{c.NetworkMode, c.IPC, c.PID} {
			if target, ok := strings.CutPrefix(mode, "service:"); ok {
				svc.joins = append(svc.joins, target)
			}
		}
		if svc.image != "" {
			svc.ref, svc.refErr = regclient.ParseReference(svc.image)
		}
		if fileErr == nil {
			if parsed, err := file.Service(name); err == nil {
				svc.literal = parsed.Config.Image
				svc.editable = !info.overrides && svc.literal == svc.image && svc.literal != "" &&
					!strings.Contains(svc.literal, "$") && !slices.Contains(parsed.ReadOnly, composefile.FieldImage)
			}
		}
		info.services = append(info.services, svc)
	}
	slices.SortFunc(info.services, func(a, b svcInfo) int { return strings.Compare(a.name, b.name) })
	return info, nil
}

// ---- what runs on the host ----

// serviceContainers picks a service's containers, leaving out `compose run`
// one-offs, which `up` never touches.
func serviceContainers(all []engine.Container, project, service string) []engine.Container {
	var out []engine.Container
	for _, c := range all {
		if c.Project() == project && c.ComposeService() == service && c.Labels[oneoffLabel] != "True" {
			out = append(out, c)
		}
	}
	return out
}

// localState is what the host knows about one service.
type localState struct {
	known      bool // Docker answered
	containers []engine.Container
	image      engine.ImageInspect // oldest image among the containers, or what Up would use
	hasImage   bool
	digests    []string // repository digests of image for the service's repository
	built      bool     // compose built image for this service here
}

func (l localState) deployed() bool { return len(l.containers) > 0 }

// repoDigests picks the digests recorded for ref's repository.
func repoDigests(img engine.ImageInspect, ref regclient.Reference) []string {
	var out []string
	for _, entry := range img.RepoDigests {
		repo, digest, ok := strings.Cut(entry, "@")
		if !ok {
			continue
		}
		parsed, err := regclient.ParseReference(repo)
		if err == nil && parsed.Registry == ref.Registry && parsed.Repository == ref.Repository {
			out = append(out, digest)
		}
	}
	return out
}

func (s *Service) local(ctx context.Context, all []engine.Container, engineErr error, project string, svc svcInfo) localState {
	if engineErr != nil {
		return localState{}
	}
	l := localState{known: true, containers: serviceContainers(all, project, svc.name)}
	var ids []string
	for _, c := range l.containers {
		if !slices.Contains(ids, c.ImageID) {
			ids = append(ids, c.ImageID)
		}
	}
	slices.Sort(ids)
	if len(ids) == 0 && svc.image != "" {
		ids = []string{svc.image}
	}
	for _, id := range ids {
		img, err := s.cfg.Engine.InspectImage(ctx, id)
		if err != nil {
			continue
		}
		if !l.hasImage || img.Created.Before(l.image.Created) {
			l.image, l.hasImage = img, true
		}
	}
	if l.hasImage {
		l.digests = repoDigests(l.image, svc.ref)
		if len(l.digests) == 0 && l.deployed() {
			l.digests = s.supersededDigest(ctx, l.image.ID, svc)
		}
		l.built = svc.build && l.image.Labels[projectLabel] == project
	}
	return l
}

// supersededDigest finds the digest of an image whose tag has moved on, say by
// the update of another stack. The containerd image store then no longer
// records one for it, but there an image's ID is its repository digest.
func (s *Service) supersededDigest(ctx context.Context, imageID string, svc svcInfo) []string {
	if svc.refErr != nil || svc.image == "" {
		return nil
	}
	now, err := s.cfg.Engine.InspectImage(ctx, svc.image)
	if err != nil || now.ID == imageID || !slices.Contains(repoDigests(now, svc.ref), now.ID) {
		return nil
	}
	return []string{imageID}
}

// staticStatus is the status that follows from the file and the host alone,
// "" when the registry has a say. Those services are never looked up.
var imageID = regexp.MustCompile(`^(sha256:)?[0-9a-f]{64}$`)

func staticStatus(policy string, svc svcInfo, l localState) string {
	switch {
	case policy == PolicyOff:
		return "off"
	case svc.image == "" && svc.build:
		return "build_only"
	case imageID.MatchString(svc.image):
		return "local_only"
	case svc.refErr != nil || svc.image == "":
		return "error"
	}
	if _, ok := imageref.Parse(svc.image); ok || svc.ref.Registry == imageref.Domain {
		return "library"
	}
	switch {
	case svc.ref.Digest != "":
		return "pinned"
	case l.hasImage && (len(l.digests) == 0 || l.built):
		return "local_only"
	}
	return ""
}

// platform is the platform images run on here, "linux/arm64/v8".
func (s *Service) platform(ctx context.Context) string {
	if cfg, err := s.cfg.Engine.RegistryConfig(ctx); err == nil && cfg.Platform != "" {
		return cfg.Platform
	}
	if runtime.GOARCH == "arm64" {
		return "linux/arm64/v8"
	}
	return "linux/" + runtime.GOARCH
}

func random() float64 { return rand.Float64() } //nolint:gosec // spreads check times, not a secret
