package regclient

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
func ParseVersionTag(tag string) (Version, bool) { return Version{}, false }

// Newer holds the highest strictly greater tag of each class, "" if none.
// Patch keeps major and minor (3-part tags only), Minor keeps major (tags of 2
// or 3 parts), Major is any.
type Newer struct {
	Patch, Minor, Major string
}

// NewerTags picks from tags those newer than current and of the same shape.
func NewerTags(current Version, tags []string) Newer { return Newer{} }
