package engine

import (
	"encoding/json"
	"fmt"
)

// dfKindKeys names each kind's field: the legacy list (below API 1.52) and the
// usage object that replaced it.
var dfKindKeys = []struct {
	kind          DFKind
	legacy, usage string
}{
	{DFImages, "Images", "ImageUsage"},
	{DFContainers, "Containers", "ContainerUsage"},
	{DFVolumes, "Volumes", "VolumeUsage"},
	{DFBuildCache, "BuildCache", "BuildCacheUsage"},
}

// decodeDF reads a /system/df answer. A kind is listed in Kinds only when the
// engine reported it, and a missing requested kind is an error, so that an
// unrecognised answer never reads as "nothing uses disk". With typed, only the
// requested kind is read; usage selects the API 1.52 shape.
func decodeDF(body []byte, requested DFKind, typed, usage bool) (DFSnapshot, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return DFSnapshot{}, fmt.Errorf("decode system df: %w", err)
	}
	var out DFSnapshot
	for _, k := range dfKindKeys {
		if typed && k.kind != requested {
			continue
		}
		name := k.legacy
		if usage {
			name = k.usage
		}
		raw, ok := fields[name]
		if !ok || usage && string(raw) == "null" {
			if k.kind == requested {
				return DFSnapshot{}, fmt.Errorf("decode system df: response has no %s", name)
			}
			continue
		}
		var err error
		switch k.kind {
		case DFImages:
			out.Images, err = decodeDFList[DFImage](raw, usage)
		case DFContainers:
			out.Containers, err = decodeDFList[DFContainer](raw, usage)
		case DFVolumes:
			out.Volumes, err = decodeDFList[DFVolume](raw, usage)
		case DFBuildCache:
			out.BuildCache, err = decodeDFList[DFBuildCacheRecord](raw, usage)
		}
		if err != nil {
			return DFSnapshot{}, fmt.Errorf("decode system df %s: %w", name, err)
		}
		out.Kinds = append(out.Kinds, k.kind)
	}
	return out, nil
}

// decodeDFList reads a legacy list, or the Items of a usage object. The engine
// omits an empty Items and a zero TotalCount, and otherwise the two agree when
// it honoured verbose=1.
func decodeDFList[T any](raw json.RawMessage, usage bool) ([]T, error) {
	if !usage {
		var list []T
		err := json.Unmarshal(raw, &list)
		return list, err
	}
	var object struct {
		TotalCount int
		Items      []T
	}
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	if len(object.Items) != object.TotalCount {
		return nil, fmt.Errorf("%d of %d items listed", len(object.Items), object.TotalCount)
	}
	return object.Items, nil
}
