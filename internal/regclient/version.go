package regclient

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var versionPattern = regexp.MustCompile(`^(v?)([0-9]+(?:\.[0-9]+){0,2})(?:-([A-Za-z0-9_.-]+))?$`)

// TagShape is the form of a version tag; only tags of equal shape are compared.
type TagShape struct {
	VPrefix bool
	Parts   int
	Suffix  string
}

// Version is a parsed version tag. Parts beyond Shape.Parts are zero.
type Version struct {
	Shape TagShape
	Nums  [3]int
}

// ParseVersionTag parses an optional "v", 1 to 3 dot-separated integers and an
// optional "-suffix". It reports false for any other tag.
func ParseVersionTag(tag string) (Version, bool) {
	m := versionPattern.FindStringSubmatch(tag)
	if m == nil {
		return Version{}, false
	}
	parts := strings.Split(m[2], ".")
	v := Version{Shape: TagShape{VPrefix: m[1] != "", Parts: len(parts), Suffix: m[3]}}
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil {
			return Version{}, false
		}
		v.Nums[i] = n
	}
	return v, true
}

// Newer holds the highest strictly greater tag of each class, "" if none.
// Patch keeps major and minor (3-part tags only), Minor keeps major (tags of 2
// or 3 parts), Major is any.
type Newer struct {
	Patch, Minor, Major string
}

// NewerTags picks from tags those newer than current and of the same shape.
func NewerTags(current Version, tags []string) Newer {
	var out Newer
	patch, minor, major := current.Nums, current.Nums, current.Nums
	raise := func(best *[3]int, name *string, v Version, tag string) {
		if slices.Compare(v.Nums[:], best[:]) > 0 {
			*best, *name = v.Nums, tag
		}
	}
	for _, tag := range tags {
		v, ok := ParseVersionTag(tag)
		if !ok || v.Shape != current.Shape {
			continue
		}
		raise(&major, &out.Major, v, tag)
		if current.Shape.Parts < 2 || v.Nums[0] != current.Nums[0] {
			continue
		}
		raise(&minor, &out.Minor, v, tag)
		if current.Shape.Parts == 3 && v.Nums[1] == current.Nums[1] {
			raise(&patch, &out.Patch, v, tag)
		}
	}
	return out
}
