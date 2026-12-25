package storage

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rcss-labs/stackstead/internal/engine"
)

type retained struct {
	images []RollbackImage
	err    error
}

func (r *retained) RetainedImages(context.Context) ([]RollbackImage, error) { return r.images, r.err }

const (
	keptID  = "sha256:aaaaaaaaaaaa"
	looseID = "sha256:bbbbbbbbbbbb"
)

func rollbackFixture(t *testing.T) (*Service, *cleanupEngine, *retained) {
	t.Helper()
	s, e, _ := cleanupFixture(t)
	source := &retained{images: []RollbackImage{{ID: keptID, Stack: "media", Service: "jellyfin"}}}
	s.cfg.Rollbacks = source
	// Both dangling: the rollback tag of the first one was removed by hand.
	e.images = []engine.Image{{ID: keptID, Size: 5}, {ID: looseID, Size: 7}}
	return s, e, source
}

func TestInventoryShowsRollbackImagesAsProtected(t *testing.T) {
	s, _, _ := rollbackFixture(t)
	inv, err := s.Inventory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range inv.Images {
		kept := i.ID == keptID
		if (i.Protection != nil) != kept || kept && (i.Protection.Reason != "rollback" || i.Protection.Stack != "media") {
			t.Errorf("%s: protection = %+v", i.ID, i.Protection)
		}
	}
}

func TestPlansExcludeRollbackImages(t *testing.T) {
	s, _, _ := rollbackFixture(t)
	p := plan(t, s, PlanRequest{Kind: "images", Selection: "dangling"})
	if len(p.Items) != 1 || p.Items[0].ID != looseID {
		t.Fatalf("items = %+v", p.Items)
	}
	if len(p.Protected) != 1 || p.Protected[0].ID != keptID || p.Protected[0].Reason != "rollback" || p.Protected[0].Stack != "media" {
		t.Errorf("protected = %+v", p.Protected)
	}
	_, err := s.CreatePlan(context.Background(), PlanRequest{Kind: "image", Ref: keptID})
	if !errors.Is(err, ErrConflict) || !strings.Contains(err.Error(), "jellyfin") || !strings.Contains(err.Error(), "media") {
		t.Errorf("single delete: %v", err)
	}
}

// An update may run between planning and confirming.
func TestExecutionRechecksRollbackImages(t *testing.T) {
	for name, change := range map[string]func(*retained){
		"newly retained": func(r *retained) { r.images = []RollbackImage{{ID: looseID, Stack: "media", Service: "x"}} },
		"lookup fails":   func(r *retained) { r.err = errors.New("db locked") },
	} {
		s, e, source := rollbackFixture(t)
		p := plan(t, s, PlanRequest{Kind: "images", Selection: "dangling"})
		change(source)
		confirm(t, s, p)
		if len(e.removed) != 0 {
			t.Errorf("%s: removed %v", name, e.removed)
		}
	}
}

func TestImagePlansAreRefusedWithoutRollbackRecords(t *testing.T) {
	s, e, source := rollbackFixture(t)
	source.err = errors.New("db locked")
	for _, r := range []PlanRequest{{Kind: "images", Selection: "dangling"}, {Kind: "image", Ref: looseID}} {
		if _, err := s.CreatePlan(context.Background(), r); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: %v", r.Kind, err)
		}
	}
	e.volumes = []engine.Volume{volume("data")}
	if _, err := s.CreatePlan(context.Background(), PlanRequest{Kind: "volume", Name: "data"}); err != nil {
		t.Errorf("volume plans do not depend on it: %v", err)
	}
	if _, err := s.Inventory(context.Background()); err != nil {
		t.Errorf("the screen must still load: %v", err)
	}
}
