package backup

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/rcss-labs/stackstead/internal/engine"
	"github.com/rcss-labs/stackstead/internal/images"
	"github.com/rcss-labs/stackstead/internal/peers"
	"github.com/rcss-labs/stackstead/internal/registry"
	"github.com/rcss-labs/stackstead/internal/secret"
	"github.com/rcss-labs/stackstead/internal/stacks"
	"github.com/rcss-labs/stackstead/internal/store"
)

// archiveNames closes w and lists the entry names (without the manifest).
func archiveNames(t *testing.T, w *Writer, buf *bytes.Buffer) []string {
	t.Helper()
	if err := w.Close(Manifest{}); err != nil {
		t.Fatal(err)
	}
	r, err := newPlainReader(buf)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for {
		h, _, err := r.Next()
		if err != nil {
			break
		}
		if h.Name != ManifestEntryName {
			names = append(names, h.Name)
		}
	}
	sort.Strings(names)
	return names
}

func writeTree(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCollectStackFilesSkipsBindSources(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"compose.yaml": "services: {}", ".env": "A=1", "data/big": "xxxx"})
	var buf bytes.Buffer
	w := NewWriter(&buf)
	items, err := CollectStackFiles(w, stacks.Entry{Name: "web", ComposePath: filepath.Join(dir, "compose.yaml")}, []string{filepath.Join(dir, "data")})
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("unexpected items %+v", items)
	}
	want := []string{"base/stacks/web/", "base/stacks/web/.env", "base/stacks/web/compose.yaml"}
	if got := archiveNames(t, w, &buf); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestCollectStackFilesSkipsSpecialFiles(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"compose.yaml": "x"})
	if err := syscall.Mkfifo(filepath.Join(dir, "pipe"), 0o600); err != nil {
		t.Skip("mkfifo unavailable:", err)
	}
	var buf bytes.Buffer
	w := NewWriter(&buf)
	items, err := CollectStackFiles(w, stacks.Entry{Name: "web", ComposePath: filepath.Join(dir, "compose.yaml")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != "skipped" || items[0].Note == "" || items[0].Stack != "web" {
		t.Fatalf("items = %+v", items)
	}
	for _, n := range archiveNames(t, w, &buf) {
		if n == "base/stacks/web/pipe" {
			t.Fatal("fifo was archived")
		}
	}
}

func TestCollectStackFilesSymlinks(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"compose.yaml": "x", "conf/a": "1"})
	for link, target := range map[string]string{"inside": "conf/a", "outside": "../elsewhere", "abs": "/etc/passwd"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	w := NewWriter(&buf)
	items, err := CollectStackFiles(w, stacks.Entry{Name: "web", ComposePath: filepath.Join(dir, "compose.yaml")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("want 2 skipped symlinks, got %+v", items)
	}
	for _, it := range items {
		if it.Status != "skipped" || it.Note != "symlink points outside the archived directory" {
			t.Fatalf("item %+v", it)
		}
	}
	got := archiveNames(t, w, &buf)
	var hasInside bool
	for _, n := range got {
		if n == "base/stacks/web/inside" {
			hasInside = true
		}
		if n == "base/stacks/web/outside" || n == "base/stacks/web/abs" {
			t.Fatalf("escaping symlink archived: %v", got)
		}
	}
	if !hasInside {
		t.Fatalf("inside symlink missing: %v", got)
	}
}

func TestCollectDirMissingIsNotAnError(t *testing.T) {
	var buf bytes.Buffer
	items, err := CollectDir(NewWriter(&buf), filepath.Join(t.TempDir(), "nope"), "base/images-library")
	if err != nil || len(items) != 0 {
		t.Fatalf("items=%v err=%v", items, err)
	}
}

type fakeEngine struct {
	networks    []engine.Network
	archiveErr  error
	archive     []byte
	removed     []string
	removeForce []bool
	spec        engine.HelperSpec
	archivePath string
}

func (f *fakeEngine) CreateContainer(_ context.Context, spec engine.HelperSpec) (string, error) {
	f.spec = spec
	return "helper1", nil
}
func (f *fakeEngine) StartContainer(context.Context, string) error       { return nil }
func (f *fakeEngine) WaitContainer(context.Context, string) (int, error) { return 0, nil }
func (f *fakeEngine) RemoveContainer(_ context.Context, id string, force bool) error {
	f.removed = append(f.removed, id)
	f.removeForce = append(f.removeForce, force)
	return nil
}
func (f *fakeEngine) GetArchive(_ context.Context, _ string, path string) (io.ReadCloser, error) {
	f.archivePath = path
	if f.archiveErr != nil {
		return nil, f.archiveErr
	}
	return io.NopCloser(bytes.NewReader(f.archive)), nil
}
func (f *fakeEngine) PutArchive(context.Context, string, string, io.Reader) error { return nil }
func (f *fakeEngine) PullImage(context.Context, string, func(string)) error       { return nil }
func (f *fakeEngine) InspectImage(context.Context, string) (engine.ImageInspect, error) {
	return engine.ImageInspect{}, errors.New("not found")
}
func (f *fakeEngine) SaveImage(context.Context, string) (io.ReadCloser, error) { return nil, nil }
func (f *fakeEngine) LoadImage(context.Context, io.Reader) error               { return nil }
func (f *fakeEngine) Networks(context.Context) ([]engine.Network, error)       { return f.networks, nil }
func (f *fakeEngine) CreateNetwork(context.Context, engine.NetworkSpec) (string, error) {
	return "", nil
}
func (f *fakeEngine) InspectVolume(context.Context, string) (engine.VolumeInspect, error) {
	return engine.VolumeInspect{}, nil
}
func (f *fakeEngine) CreateVolume(context.Context, string, map[string]string) error { return nil }
func (f *fakeEngine) InspectContainer(context.Context, string) (engine.ContainerInspect, error) {
	return engine.ContainerInspect{}, nil
}
func (f *fakeEngine) Containers(context.Context) ([]engine.Container, error)     { return nil, nil }
func (f *fakeEngine) ContainerAction(context.Context, string, string, int) error { return nil }

func TestCollectNetworksOnlyStacksteadCreated(t *testing.T) {
	eng := &fakeEngine{networks: []engine.Network{
		{Name: "mine", Driver: "bridge", Internal: true, Labels: map[string]string{"dev.stackstead.created": "true"}},
		{Name: "compose_default", Driver: "bridge", Labels: map[string]string{"com.docker.compose.project": "x"}},
		{Name: "bridge", Driver: "bridge"},
	}}
	data, n, err := CollectNetworks(context.Background(), eng)
	if err != nil || n != 1 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	var specs []engine.NetworkSpec
	if err := json.Unmarshal(data, &specs); err != nil {
		t.Fatal(err)
	}
	if len(specs) != 1 || specs[0].Name != "mine" || specs[0].Driver != "bridge" || !specs[0].Internal {
		t.Fatalf("specs = %+v", specs)
	}
}

func TestCollectDBSnapshotAndCleanup(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	path, cleanup, err := CollectDB(context.Background(), db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Stat(path); err != nil || st.Size() == 0 {
		t.Fatalf("snapshot missing: %v", err)
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("cleanup left the snapshot")
	}
}

func TestCollectStackFilesKeepsComposeAndEnvDespiteBinds(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"compose.yaml": "x", "compose.override.yml": "y", "docker-compose.yaml": "z", ".env": "A=1", "data/big": "xxxx", "other": "o"})
	entry := stacks.Entry{Name: "web", ComposePath: filepath.Join(dir, "compose.yaml")}
	skip := []string{dir, filepath.Join(dir, ".env"), filepath.Join(dir, "compose.yaml"), filepath.Join(dir, "data")}
	var buf bytes.Buffer
	w := NewWriter(&buf)
	items, err := CollectStackFiles(w, entry, skip)
	if err != nil || len(items) != 0 {
		t.Fatalf("items=%v err=%v", items, err)
	}
	got := archiveNames(t, w, &buf)
	for _, must := range []string{"base/stacks/web/compose.yaml", "base/stacks/web/compose.override.yml", "base/stacks/web/docker-compose.yaml", "base/stacks/web/.env"} {
		if !slices.Contains(got, must) {
			t.Fatalf("%s missing: %v", must, got)
		}
	}
	for _, n := range got {
		if strings.HasPrefix(n, "base/stacks/web/data") {
			t.Fatalf("bind source archived: %v", got)
		}
	}
}

func TestCollectStackFilesUnreadableDirIsRecorded(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"compose.yaml": "x", "locked/f": "1"})
	if err := os.Chmod(filepath.Join(dir, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "locked"), 0o755)
	var buf bytes.Buffer
	w := NewWriter(&buf)
	items, err := CollectStackFiles(w, stacks.Entry{Name: "web", ComposePath: filepath.Join(dir, "compose.yaml")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Status != "failed" || items[0].Note == "" {
		t.Fatalf("items = %+v", items)
	}
	if !slices.Contains(archiveNames(t, w, &buf), "base/stacks/web/compose.yaml") {
		t.Fatal("compose.yaml lost")
	}
}

func TestCollectDBFailureLeavesNoTempDir(t *testing.T) {
	db, err := store.Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	tmp := t.TempDir()
	if _, _, err := CollectDB(context.Background(), db, tmp); err == nil {
		t.Fatal("want error from a closed db")
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Fatalf("temp dir left behind: %v", entries)
	}
}

// A bind of a single file (./nginx.conf:/etc/nginx/nginx.conf) is part of the
// stack's files, not volume data, so the base keeps it; directory binds are
// still left to the volume copy.
func TestCollectStackFilesKeepsFileBinds(t *testing.T) {
	dir := t.TempDir()
	writeTree(t, dir, map[string]string{"compose.yaml": "services: {}", "nginx.conf": "server {}", "data/big": "xxxx"})
	var buf bytes.Buffer
	w := NewWriter(&buf)
	skip := []string{filepath.Join(dir, "nginx.conf"), filepath.Join(dir, "data")}
	if _, err := CollectStackFiles(w, stacks.Entry{Name: "web", ComposePath: filepath.Join(dir, "compose.yaml")}, skip); err != nil {
		t.Fatal(err)
	}
	want := []string{"base/stacks/web/", "base/stacks/web/compose.yaml", "base/stacks/web/nginx.conf"}
	if got := archiveNames(t, w, &buf); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
}

func TestCollectDBStripsSecrets(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const (
		s3Secret   = "S3-SECRET-VALUE-0001"
		ghToken    = "GITHUB-TOKEN-VALUE-0002"
		peerCred   = "PEER-CREDENTIAL-VALUE-0003"
		ecrSecret  = "ECR-SECRET-VALUE-0004"
		hubToken   = "HUB-TOKEN-VALUE-0005"
		peerMarker = "peer-marker-name"
		regMarker  = "registry-marker-name"
		instanceID = "instance-id-marker"
		userMarker = "user-marker-name"
	)
	cfg := defaultConfig()
	cfg.S3 = S3Dest{Bucket: "b", SecretKey: secret.Secret(s3Secret)}
	if err := NewConfigStore(db).Save(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := images.NewSettingsStore(db).SetGitHubToken(ctx, secret.Secret(ghToken)); err != nil {
		t.Fatal(err)
	}
	if err := peers.NewStore(db, time.Now).InsertPeer(ctx, peers.Peer{
		InstanceID: "peer-1", Name: peerMarker, URL: "https://peer.example", OutCredential: peers.Secret(peerCred), State: peers.StateActive,
	}, ""); err != nil {
		t.Fatal(err)
	}
	rs := registry.NewStore(db, time.Now)
	for _, r := range []registry.Registry{
		{Name: regMarker, Kind: registry.KindECR, Host: "1.dkr.ecr.eu-west-1.amazonaws.com", ECR: registry.ECR{Region: "eu-west-1", SecretAccessKey: secret.Secret(ecrSecret)}},
		{Name: regMarker + "-hub", Kind: registry.KindDockerHub, Hub: registry.Hub{Username: "u", Token: secret.Secret(hubToken)}},
	} {
		if _, err := rs.Create(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range []string{
		`INSERT INTO settings(key, value) VALUES('instance_id', '` + instanceID + `')`,
		`INSERT INTO users(username, password_hash, created_at) VALUES('` + userMarker + `', 'hash', 1)`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}

	path, cleanup, err := CollectDB(ctx, db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, secretValue := range []string{s3Secret, ghToken, peerCred, ecrSecret, hubToken} {
		if bytes.Contains(raw, []byte(secretValue)) {
			t.Errorf("snapshot bytes contain %q", secretValue)
		}
	}
	for _, marker := range []string{peerMarker, regMarker, instanceID, userMarker} {
		if !bytes.Contains(raw, []byte(marker)) {
			t.Errorf("snapshot lost the non-secret %q", marker)
		}
	}
	snap, err := store.OpenExisting(path, store.OpenOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var id string
	if err := snap.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'instance_id'`).Scan(&id); err != nil || id != instanceID {
		t.Fatalf("instance_id = %q, %v", id, err)
	}
	// The live database is untouched.
	if got, _ := NewConfigStore(db).Load(ctx); got.S3.SecretKey.Reveal() != s3Secret {
		t.Fatal("stripping the snapshot changed the live database")
	}
}

// A restored host must not message anyone: its channels come back without
// secrets and disabled, and the old host's incidents are gone.
func TestCollectDBStripsNotificationChannels(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "live.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		`INSERT INTO notify_channels (id, name, type, enabled, min_severity, config, secrets, created_at)
			VALUES (1, 'phone', 'telegram', 1, 'info', '{}', '{"botToken":"123:FAKE-never-archived"}', 0)`,
		`INSERT INTO notify_incidents (key, kind, severity, message, state, active, first_seen, changed_at)
			VALUES ('k', 'unhealthy', 'danger', 'm', 'open', 1, 0, 0)`,
		`INSERT INTO notify_incident_channels (incident_key, channel_id) VALUES ('k', 1)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	path, cleanup, err := CollectDB(ctx, db, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	raw, err := os.ReadFile(path)
	if err != nil || bytes.Contains(raw, []byte("FAKE-never-archived")) {
		t.Fatalf("the token is in the snapshot (%v)", err)
	}
	snap, err := store.OpenExisting(path, store.OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer snap.Close()
	var enabled, incidents int
	var secrets string
	if err := snap.QueryRow(`SELECT enabled, secrets, (SELECT COUNT(*) FROM notify_incidents)
		FROM notify_channels WHERE id = 1`).Scan(&enabled, &secrets, &incidents); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || secrets != "{}" || incidents != 0 {
		t.Fatalf("enabled %d secrets %q incidents %d", enabled, secrets, incidents)
	}
	if !strings.Contains(noteCredentialsStripped, "notification channel") {
		t.Errorf("note = %q", noteCredentialsStripped)
	}
}
