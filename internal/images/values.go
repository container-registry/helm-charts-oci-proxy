package images

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// Options are the inputs of a rewrite that come from the configuration.
type Options struct {
	Mapping *Mapping
	// Implicit rewrites references without a registry as docker.io.
	Implicit bool
	// Composed holds ComposedKey values of image maps whose registry another
	// chart of the archive supplies; their references are not given docker.io.
	Composed map[string]bool
}

// ComposedKey names the image map at the dot-separated key path p in the
// values of chart directory dir.
func ComposedKey(dir, p string) string { return dir + "\x00" + p }

// Layout is what a values file tells about the registries its templates
// compose, for the image maps that another chart of the archive overrides
// or provides defaults for.
type Layout struct {
	// Registries are the dot-separated key paths of maps with a registry
	// key, even an empty one, outside sequences: Helm merges maps of a
	// parent's values into its subchart's but replaces sequences.
	Registries []string
	// ChartRegistry is set by a registry-only key with a registry value.
	ChartRegistry bool
	// GlobalRegistry is set when that key is under global, which Helm also
	// passes to the subcharts.
	GlobalRegistry bool
}

func childPath(p, key string) string {
	if p == "" {
		return key
	}
	return p + "." + key
}

// maxPaths bounds the key paths kept per node; aliases can give a node many.
const maxPaths = 16

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// imageKeys are the keys a reference is composed from. A mapping that repeats
// one of them is ambiguous: which value Helm uses depends on its YAML parser.
var imageKeys = map[string]bool{"registry": true, "repository": true, "image": true, "tag": true, "digest": true}

// maxMergeDepth bounds nested "<<" merge keys.
const maxMergeDepth = 32

// workBudget bounds the steps of one file: nodes visited plus keys copied by
// merges. Merges multiply work (n mappings merging one with k keys copy n*k),
// so a small file could otherwise keep a preparation busy for minutes. The
// largest real values file seen, kube-prometheus-stack, needs well under 1%.
const workBudget = 4 << 20

// ctxCheckEvery spaces the context checks of the walk.
const ctxCheckEvery = 1024

// Splice replaces Len bytes at offset Off of a file with Repl.
type Splice struct {
	Off, Len int
	Repl     string
}

// Apply returns src with the splices, sorted by offset and not overlapping,
// applied.
func Apply(src []byte, splices []Splice) []byte {
	size := len(src)
	for _, sp := range splices {
		size += len(sp.Repl) - sp.Len
	}
	out := make([]byte, 0, size)
	pos := 0
	for _, sp := range splices {
		out = append(out, src[pos:sp.Off]...)
		out = append(out, sp.Repl...)
		pos = sp.Off + sp.Len
	}
	return append(out, src[pos:]...)
}

// RewriteValues finds the image references of a values.yaml and returns the
// splices that replace the registry of every mapped one in place, sorted by
// offset; none when nothing is rewritten. dir is recorded in the findings. An
// error means the file cannot be rewritten safely.
func RewriteValues(ctx context.Context, src []byte, dir string, opt Options) (splices []Splice, findings []Finding, layout Layout, err error) {
	body := bytes.TrimPrefix(src, utf8BOM)
	var doc yaml.Node
	if err := yaml.Unmarshal(body, &doc); err != nil {
		return nil, nil, Layout{}, err
	}
	s := newScanner(ctx, body, dir, opt)
	s.rootRegistryKeys(&doc)
	s.walk(&doc, "", nil)
	s.finish()
	if s.err != nil {
		return nil, nil, Layout{}, s.err
	}
	splices, err = s.text.splices(s.edits, len(src)-len(body))
	if err != nil {
		return nil, nil, Layout{}, err
	}
	s.layout.ChartRegistry = s.chartRegistry
	return splices, s.findings, s.layout, nil
}

type scanner struct {
	ctx      context.Context
	work     int
	fields   map[*yaml.Node]map[string]*yaml.Node
	text     *source
	dir      string
	opt      Options
	findings []Finding
	edits    []edit
	visited  map[*yaml.Node]bool
	err      error
	// chartRegistry is set by a registry-only key with a registry value: the
	// templates prepend it to references without a registry.
	chartRegistry bool
	// readers are the image maps, and the strings found by their key, with
	// the scalars they read and the edits they want of them; readersOf
	// indexes them by scalar, in the order the scalars were first read.
	readers   []reader
	readersOf map[*yaml.Node][]int
	readOrder []*yaml.Node
	layout    Layout
	// parents are the places a node is the value of, the first one and one
	// per alias that refers to it, for its key paths.
	parents map[*yaml.Node][]parentKey
	paths   map[*yaml.Node][]string
	// nodes holds the map or scalar of each finding that has one, and
	// registryMaps the maps with a registry key.
	nodes        map[int]*yaml.Node
	registryMaps []*yaml.Node
	// items are the first sequence a map or sequence is an item of, and names
	// the string that names the image of each finding, both for Finding.At.
	items map[*yaml.Node]sequenceItem
	names map[int]nameKey
	// repeated are the nodes that are an item of more than one sequence.
	repeated map[*yaml.Node]bool
}

type sequenceItem struct {
	sequence *yaml.Node
	index    int
}

// nameKey is the string at key of mapping node, or node itself without a key.
type nameKey struct {
	node *yaml.Node
	key  string
}

// parentKey is a mapping and the key a node is the value of; a nil mapping
// is the document root.
type parentKey struct {
	mapping *yaml.Node
	key     string
}

// reader is an image map, a string found by its key or a registry-only key:
// the scalars it composes a reference from and the edits it wants of them.
type reader struct {
	nodes []*yaml.Node
	// finding is the index of its finding, -1 when it made none.
	finding int
	edits   []edit
	// implicit marks edits that give a reference without a registry
	// docker.io, held back until the whole file is read; see finish.
	implicit bool
	dropped  bool
}

// read records a reader of the non-nil nodes.
func (s *scanner) read(r reader, nodes ...*yaml.Node) {
	i := len(s.readers)
	for _, n := range nodes {
		if n == nil || slices.Contains(r.nodes, n) {
			continue
		}
		r.nodes = append(r.nodes, n)
		if s.readersOf[n] == nil {
			s.readOrder = append(s.readOrder, n)
		}
		s.readersOf[n] = append(s.readersOf[n], i)
	}
	s.readers = append(s.readers, r)
}

func newScanner(ctx context.Context, body []byte, dir string, opt Options) *scanner {
	return &scanner{ctx: ctx, text: newSource(body), dir: dir, opt: opt,
		visited: map[*yaml.Node]bool{}, fields: map[*yaml.Node]map[string]*yaml.Node{},
		parents: map[*yaml.Node][]parentKey{}, paths: map[*yaml.Node][]string{}, nodes: map[int]*yaml.Node{},
		items: map[*yaml.Node]sequenceItem{}, names: map[int]nameKey{}, repeated: map[*yaml.Node]bool{}, readersOf: map[*yaml.Node][]int{}}
}

// maxKeyDepth bounds the keys of a key path. Real values nest a few dozen
// keys deep; aliases of maps in sequence items chain paths without nesting.
const maxKeyDepth = 128

// keyPaths returns the dot-separated key paths a node is reachable under,
// through every alias, at most maxPaths. Paths through sequences are left
// out: Helm replaces sequences of a parent's values instead of merging them.
// Every byte of a path is charged to the work budget.
func (s *scanner) keyPaths(n *yaml.Node) []string { return s.keyPathsAt(n, 0) }

func (s *scanner) keyPathsAt(n *yaml.Node, depth int) []string {
	if ps, ok := s.paths[n]; ok || s.err != nil {
		return ps
	}
	if depth > maxKeyDepth {
		s.err = fmt.Errorf("line %d: key path deeper than %d keys", n.Line, maxKeyDepth)
		return nil
	}
	if s.err = s.spend(1); s.err != nil {
		return nil
	}
	// Marks n in progress, so an alias of its own ancestor ends here.
	s.paths[n] = nil
	var out []string
	for _, pk := range s.parents[n] {
		from := []string{""}
		if pk.mapping != nil {
			from = nil
			for _, q := range s.keyPathsAt(pk.mapping, depth+1) {
				p := childPath(q, pk.key)
				if s.err = s.spend(len(p)); s.err != nil {
					return nil
				}
				from = append(from, p)
			}
		}
		if s.err != nil {
			return nil
		}
		for _, q := range from {
			if len(out) < maxPaths && !slices.Contains(out, q) {
				out = append(out, q)
			}
		}
	}
	s.paths[n] = out
	return out
}

// reportPaths sets At of every finding. The report keeps few paths, so once a
// file has more than it can use the rest is not computed; it never fails a
// file that would be rewritten without it.
func (s *scanner) reportPaths() {
	size := 0
	for i := range s.findings {
		at, ok := s.names[i]
		if !ok {
			continue
		}
		if size > maxReportPathBytes {
			return
		}
		f := &s.findings[i]
		for _, p := range f.Paths {
			// Values read through "<<" are listed under the key that merges them.
			if at.key != "" {
				p = childPath(p, at.key)
			}
			if len(p) <= maxReportPathLen && !slices.Contains(strings.Split(p, "."), "<<") {
				f.At = append(f.At, p)
				size += len(p)
			}
		}
		if len(f.At) == 0 {
			if p := s.itemPath(at); p != "" {
				f.At = []string{p}
				size += len(p)
			}
		}
	}
}

// itemPath returns the key path of at through the first place each of its
// ancestors was found at, sequence items as [i], and "" for one through a
// merge key or longer than a report keeps.
func (s *scanner) itemPath(at nameKey) string {
	segments := []string{at.key}
	size := len(at.key)
	for n := at.node; n != nil; {
		var seg string
		if ps := s.parents[n]; len(ps) > 0 {
			seg, n = ps[0].key, ps[0].mapping
			if n == nil {
				break
			}
		} else if it, ok := s.items[n]; ok {
			seg, n = "["+strconv.Itoa(it.index)+"]", it.sequence
		} else {
			return ""
		}
		segments = append(segments, seg)
		if size += len(seg); seg == "<<" || size > maxReportPathLen || len(segments) > maxKeyDepth {
			return ""
		}
	}
	var b strings.Builder
	for _, seg := range slices.Backward(segments) {
		if b.Len() > 0 && seg != "" && seg[0] != '[' {
			b.WriteByte('.')
		}
		b.WriteString(seg)
	}
	return b.String()
}

// spend counts n steps and fails once the budget is used up or the context
// ended.
func (s *scanner) spend(n int) error {
	before := s.work
	s.work += n
	if s.work > workBudget {
		return fmt.Errorf("image discovery exceeds its work budget of %d steps (merge keys and key paths multiply work)", workBudget)
	}
	if s.work/ctxCheckEvery != before/ctxCheckEvery {
		return s.ctx.Err()
	}
	return nil
}

func resolve(n *yaml.Node) *yaml.Node {
	for i := 0; n != nil && n.Kind == yaml.AliasNode && i < maxMergeDepth; i++ {
		n = n.Alias
	}
	return n
}

// walk visits every mapping once, also through aliases, so an anchored image
// is found once however often it is referenced. key is the key n is the value
// of in mapping parent, empty for a sequence item and the document.
func (s *scanner) walk(n *yaml.Node, key string, parent *yaml.Node) {
	sequence := parent != nil && parent.Kind == yaml.SequenceNode
	if sequence {
		parent = nil
	}
	n = resolve(n)
	if n == nil || s.err != nil {
		return
	}
	// A sequence item has no key path.
	if n.Kind != yaml.DocumentNode && !sequence && len(s.parents[n]) < maxPaths {
		s.parents[n] = append(s.parents[n], parentKey{mapping: parent, key: key})
	}
	if s.visited[n] {
		return
	}
	if s.err = s.spend(1); s.err != nil {
		return
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			s.walk(c, "", nil)
		}
	case yaml.SequenceNode:
		s.visited[n] = true
		for i, c := range n.Content {
			if r := resolve(c); r != nil && r.Kind != yaml.ScalarNode {
				if _, seen := s.items[r]; !seen {
					s.items[r] = sequenceItem{sequence: n, index: i}
				} else {
					s.repeated[r] = true
				}
			}
			s.walk(c, "", n)
		}
	case yaml.MappingNode:
		s.visited[n] = true
		fields, err := s.mappingFields(n, 0)
		if err != nil {
			s.err = err
			return
		}
		if _, has := registryOf(fields); has {
			s.registryMaps = append(s.registryMaps, n)
		}
		isImage := s.image(fields, key, n)
		s.references(n, fields, key, isImage)
		if key == "global" {
			// Istio nests its global values under another key. Helm passes
			// only the top-level global to subcharts.
			if s.registryOnly(fields["hub"]) && slices.Contains(s.keyPaths(n), "global") {
				s.layout.GlobalRegistry = true
			}
		}
		for i := 1; i < len(n.Content); i += 2 {
			s.walk(n.Content[i], n.Content[i-1].Value, n)
		}
	}
}

// mappingFields returns the effective keys of a mapping: its own and those it
// merges with "<<". Helm reads values with sigs.k8s.io/yaml, which applies
// the pairs in document order, so a later key or merge overrides an earlier
// one; of a "<<" list the earlier entries win. The result is computed once
// per mapping, however often it is merged.
func (s *scanner) mappingFields(n *yaml.Node, depth int) (map[string]*yaml.Node, error) {
	if f, ok := s.fields[n]; ok {
		return f, nil
	}
	if depth > maxMergeDepth {
		return nil, fmt.Errorf("line %d: merge keys nested deeper than %d", n.Line, maxMergeDepth)
	}
	out := map[string]*yaml.Node{}
	own := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], resolve(n.Content[i+1])
		if k.Kind != yaml.ScalarNode || v == nil {
			continue
		}
		if k.ShortTag() == "!!merge" {
			merges := []*yaml.Node{v}
			if v.Kind == yaml.SequenceNode {
				merges = merges[:0]
				for _, c := range slices.Backward(v.Content) {
					merges = append(merges, resolve(c))
				}
			}
			for _, m := range merges {
				if m == nil || m.Kind != yaml.MappingNode {
					continue
				}
				mf, err := s.mappingFields(m, depth+1)
				if err != nil {
					return nil, err
				}
				if err := s.spend(len(mf)); err != nil {
					return nil, err
				}
				maps.Copy(out, mf)
			}
			continue
		}
		if own[k.Value] && imageKeys[k.Value] {
			return nil, fmt.Errorf("line %d: key %q is defined twice in one mapping", k.Line, k.Value)
		}
		own[k.Value] = true
		out[k.Value] = v
	}
	s.fields[n] = out
	return out, nil
}

func strScalar(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str" {
		return n
	}
	return nil
}

func isBlock(n *yaml.Node) bool {
	return n != nil && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0
}

// imageEvidence are the keys that make a mapping with a name key an image.
var imageEvidence = []string{"registry", "repository", "tag", "digest", "hub"}

// imageLike reports whether a key names an image: "image" or a camelCase
// key ending in "Image" such as controllerImage.
func imageLike(key string) bool {
	if key == "image" {
		return true
	}
	i := len(key) - len("Image")
	if i < 1 || key[i:] != "Image" {
		return false
	}
	c := key[i-1]
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

// image reports the reference a mapping describes, if any: a repository,
// image or name string, optionally with registry, tag and digest siblings.
// key is the key of the mapping and node the mapping, or the scalar of a
// reference found by its key; nil outside values. It returns false when the
// mapping names no image.
func (s *scanner) image(fields map[string]*yaml.Node, key string, node *yaml.Node) bool {
	return s.imageNear(fields, key, node, false)
}

// imageNear is image for a reference found by its key in a map; nearRegistry
// is set when that map has a registry key, which its templates may compose
// the reference with.
func (s *scanner) imageNear(fields map[string]*yaml.Node, key string, node *yaml.Node, nearRegistry bool) bool {
	nameAt := "repository"
	if node != nil {
		start := len(s.findings)
		defer func() {
			at := nameKey{node: node}
			if node.Kind == yaml.MappingNode {
				at.key = nameAt
			}
			for i := start; i < len(s.findings); i++ {
				s.nodes[i], s.names[i] = node, at
			}
		}()
	}
	nameNode, byName := strScalar(fields["repository"]), false
	imageNode := strScalar(fields["image"])
	// gpu-operator renders repository/image:version, the repository holding
	// the registry and namespace; the repository then takes the place of a
	// registry key.
	composed := nameNode != nil && nameNode.Value != "" && imageNode != nil && imageNode.Value != ""
	// An empty repository there is a registry left to the user, as an
	// empty registry key is (gpu-operator vgpuManager).
	emptyRepository := nameNode != nil && nameNode.Value == "" && imageNode != nil && imageNode.Value != ""
	if composed || nameNode == nil || nameNode.Value == "" {
		nameAt = "image"
	}
	if nameNode == nil || nameNode.Value == "" {
		nameNode = imageNode
	}
	if nameNode == nil || nameNode.Value == "" {
		nameNode, byName, nameAt = strScalar(fields["name"]), true, "name"
		if !imageLike(key) && !slices.ContainsFunc(imageEvidence, func(k string) bool { return fields[k] != nil }) {
			return false
		}
	}
	if nameNode == nil || nameNode.Value == "" {
		return false
	}
	regNode, hasRegistry := registryOf(fields)
	hasRegistry = hasRegistry || nearRegistry || emptyRepository
	// The map reads these scalars whatever comes of it; an edit another
	// map wants of one changes what this one renders too.
	start := len(s.findings)
	var wanted []edit
	implicit := false
	defer func(nodes ...*yaml.Node) {
		r := reader{finding: -1, edits: wanted, implicit: implicit}
		if len(s.findings) > start {
			r.finding = start
		}
		s.read(r, nodes...)
	}(regNode, nameNode, imageNode)
	tagNode := fields["tag"]
	if tagNode == nil && (composed || emptyRepository) {
		tagNode = fields["version"]
	}
	if composed {
		if strings.Contains(nameNode.Value, "://") || strings.Contains(imageNode.Value, "://") {
			return true
		}
		// A registry key besides both, or an image with a host, leaves more
		// than one way to compose them.
		if _, _, ok := splitHost(imageNode.Value); hasRegistry || ok {
			reg := ""
			if regNode != nil {
				reg = regNode.Value
			}
			s.skip(joinRegistry(joinRegistry(reg, nameNode.Value), imageNode.Value), "", ReasonAmbiguous)
			return true
		}
		regNode, nameNode = nameNode, imageNode
	}
	if _, ok := helmTag(tagNode); !ok {
		tagNode = nil
	}
	digestNode := strScalar(fields["digest"])
	regText := ""
	if regNode != nil {
		regText = regNode.Value
	}

	for _, n := range []*yaml.Node{regNode, nameNode} {
		if n != nil && strings.Contains(n.Value, "{{") {
			s.skip(joinRegistry(regText, nameNode.Value), "", ReasonTemplate)
			return true
		}
	}
	// A templated tag or digest does not touch the registry, which is
	// rewritten; the reference is reported without them.
	partial := false
	if tagNode != nil && strings.Contains(tagNode.Value, "{{") {
		tagNode, partial = nil, true
	}
	if digestNode != nil && strings.Contains(digestNode.Value, "{{") {
		digestNode, partial = nil, true
	}
	if strings.Contains(nameNode.Value, "://") || strings.Contains(regText, "://") {
		return true
	}
	if isBlock(nameNode) || isBlock(regNode) {
		raw := joinRegistry(strings.TrimSpace(regText), strings.TrimSpace(nameNode.Value))
		if repo, _, _ := SplitReference(raw); validRepository(repo) {
			s.skip(raw, "", ReasonBlockScalar)
		}
		return true
	}

	repoPart, tag, digest := SplitReference(nameNode.Value)
	base := joinRegistry(regText, repoPart)
	if !validRepository(base) {
		return true
	}
	if tag == "" && digest == "" {
		tag, _ = helmTag(tagNode)
		if digestNode != nil {
			digest = digestNode.Value
		}
	} else {
		partial = false
	}
	f := Finding{Dir: s.dir, Base: base, Suffix: suffix(tag, digest), Partial: partial,
		NeedsAppVersion: tag == "" && digest == "" && !partial}

	var hostText, path string
	hostNode := regNode
	// namespace is set for a registry value without a host, such as
	// linkerd-viz's registry: prom, a Docker Hub namespace.
	namespace := false
	switch {
	case regText != "":
		h, regPath, _ := strings.Cut(regText, "/")
		hostText, path = h, strings.TrimPrefix(regPath+"/"+repoPart, "/")
		if !isHost(h) {
			hostText, path, namespace = "", regText+"/"+repoPart, true
		}
	default:
		h, rest, ok := splitHost(repoPart)
		hostText, path, hostNode = h, rest, nameNode
		if !ok {
			hostText, path, hostNode = "", repoPart, nil
		}
	}
	f.Host = DockerHub
	if hostText != "" {
		f.Host = CanonicalHost(hostText)
	} else if !s.opt.Implicit || !namespace && (hasRegistry || byName) {
		// A sibling registry key, even an empty one, means the templates
		// compose the registry themselves; prefixing the repository would
		// double it. A name key holds only the last part of a reference
		// unless it starts with a host.
		f.Reason = ReasonImplicitDisabled
		s.findings = append(s.findings, f)
		return true
	}
	ref := splitReference{host: hostText, path: path, library: f.Host == DockerHub && singleSegment(path)}
	if hostNode == regNode && hostNode != nil || namespace {
		ref.registry = regNode
	}
	ref.name = nameNode
	t, prefix, ok := s.opt.Mapping.Find(f.Host, ref.fullPath())
	switch {
	case !ok:
		f.Reason = ReasonNoMapping
	case t == "":
		f.Reason = ReasonExcluded
	}
	if f.Reason != "" {
		s.findings = append(s.findings, f)
		return true
	}
	edits, ok := ref.edits(t, prefix)
	if !ok {
		f.Reason = ReasonPrefixRule
		s.findings = append(s.findings, f)
		return true
	}
	lib := ref.library && prefix == ""
	f.PrefixLen = ref.replaced(prefix)
	if ref.registry != nil {
		f.Coupled = s.opt.Mapping.below(f.Host, ref.registryPath())
		f.Split = prefix != "" && slices.ContainsFunc(edits, func(e edit) bool { return e.node == nameNode })
	}
	for i := range edits {
		ok, err := s.text.locate(&edits[i])
		if err != nil {
			s.err = err
			return true
		}
		if !ok {
			f.Reason = ReasonEscaped
			s.findings = append(s.findings, f)
			return true
		}
	}
	f.Target, f.Library = t, lib
	s.findings = append(s.findings, f)
	wanted, implicit = edits, hostText == "" && !namespace
	return true
}

// finish applies the held-back implicit docker.io rewrites, unless the file
// has a chart-wide registry or another chart supplies the map's registry:
// ingress-nginx renders global.image.registry/ingress-nginx/controller, and a
// docker.io target inserted there would double the registry.
func (s *scanner) finish() {
	if s.err != nil {
		return
	}
	// Lookups during the walk cached paths before every alias was read.
	clear(s.paths)
	for i, n := range s.nodes {
		if s.findings[i].Paths = s.keyPaths(n); s.err != nil {
			return
		}
	}
	s.reportPaths()
	s.components()
	seen := map[string]bool{}
	for _, n := range s.registryMaps {
		for _, p := range s.keyPaths(n) {
			if p != "" && !seen[p] {
				seen[p] = true
				s.layout.Registries = append(s.layout.Registries, p)
			}
		}
		if s.err != nil {
			return
		}
	}
	for i := range s.readers {
		r := &s.readers[i]
		if r.finding < 0 || !r.implicit && !s.findings[r.finding].Coupled {
			continue
		}
		f := &s.findings[r.finding]
		composed := slices.ContainsFunc(f.Paths, func(p string) bool { return s.opt.Composed[ComposedKey(s.dir, p)] })
		if f.Coupled {
			if composed || f.Split && s.chartRegistry {
				r.edits = nil
				f.Reason, f.Target, f.Library = ReasonPrefixRule, "", false
			}
			continue
		}
		if !s.chartRegistry && !composed {
			f.Implied = true
			continue
		}
		r.edits = nil
		f.Reason, f.Target, f.Library = ReasonImplicitDisabled, "", false
	}
	if s.err = s.shared(); s.err != nil {
		return
	}
	for _, r := range s.readers {
		if !r.dropped {
			s.edits = append(s.edits, r.edits...)
		}
	}
}

// shared drops the edits of readers of a scalar that its readers do not all
// want the same edits of: a: {registry: docker.io, repository: &r nginx} needs
// library/ inserted into r, b: {registry: quay.io, repository: *r} must keep
// it. A dropped reader keeps its scalars, so every other reader that wants
// to edit one of them is dropped as well. Each scalar is settled once it
// conflicts or nobody wants to edit it, so the work is linear.
func (s *scanner) shared() error {
	settled := map[*yaml.Node]bool{}
	queue := slices.Clone(s.readOrder)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if settled[n] {
			continue
		}
		rs := s.readersOf[n]
		if err := s.spend(len(rs)); err != nil {
			return err
		}
		first, conflict := "", false
		for j, ri := range rs {
			w := s.readers[ri].wants(n)
			if j == 0 {
				first = w
			} else if w != first {
				conflict = true
			}
		}
		if !conflict {
			settled[n] = first == ""
			continue
		}
		settled[n] = true
		for _, ri := range rs {
			r := &s.readers[ri]
			if r.dropped || len(r.edits) == 0 {
				continue
			}
			r.dropped = true
			if r.finding >= 0 {
				f := &s.findings[r.finding]
				f.Reason, f.Target, f.Library, f.Implied = ReasonSharedValue, "", false, false
			}
			queue = append(queue, r.nodes...)
		}
	}
	return nil
}

// wants returns the edits a reader wants of scalar n as text, empty for none.
func (r *reader) wants(n *yaml.Node) string {
	if r.dropped {
		return ""
	}
	var b strings.Builder
	for _, e := range r.edits {
		if e.node == n {
			fmt.Fprintf(&b, "%d\x00%s\x00", e.k, e.repl)
		}
	}
	return b.String()
}

// rootRegistryKeys handles the registry-only keys of the top level and of
// its global mapping. Only these exact keys hold an image registry: the same
// names elsewhere mean something else, such as kyverno's
// config.defaultRegistry, which its policies mutate image references to.
func (s *scanner) rootRegistryKeys(doc *yaml.Node) {
	if len(doc.Content) == 0 {
		return
	}
	root := resolve(doc.Content[0])
	if root == nil || root.Kind != yaml.MappingNode {
		return
	}
	top, err := s.mappingFields(root, 0)
	if err != nil {
		s.err = err
		return
	}
	s.registryOnly(top["imageRegistry"])
	s.registryOnly(top["defaultRegistry"])
	global := s.mapping(top["global"])
	if global == nil {
		return
	}
	g := s.registryOnly(global["imageRegistry"])
	g = s.registryOnly(global["registry"]) || g
	if image := s.mapping(global["image"]); image != nil {
		g = s.registryOnly(image["registry"]) || g
	}
	s.layout.GlobalRegistry = s.layout.GlobalRegistry || g
}

// mapping returns the effective keys of n, nil when n is no mapping.
func (s *scanner) mapping(n *yaml.Node) map[string]*yaml.Node {
	if n == nil || n.Kind != yaml.MappingNode || s.err != nil {
		return nil
	}
	f, err := s.mappingFields(n, 0)
	if err != nil {
		s.err = err
		return nil
	}
	return f
}

// registryOnly rewrites the host of a key that holds only a registry,
// host[:port][/path], such as global.imageRegistry. The finding names the
// registry, not an image, so it is partial. It reports whether the key holds
// a registry the templates prepend.
func (s *scanner) registryOnly(n *yaml.Node) bool {
	v := strScalar(n)
	if v == nil || v.Value == "" || s.err != nil {
		return false
	}
	defer func(start int) {
		for i := start; i < len(s.findings); i++ {
			s.names[i] = nameKey{node: v}
		}
	}(len(s.findings))
	switch {
	case strings.Contains(v.Value, "{{"):
		s.chartRegistry = true
		s.skip(v.Value, "", ReasonTemplate)
		return true
	case strings.Contains(v.Value, "://"):
		return false
	case isBlock(v):
		s.chartRegistry = true
		s.skip(strings.TrimSpace(v.Value), "", ReasonBlockScalar)
		return true
	}
	h, rest, _ := strings.Cut(v.Value, "/")
	if !isHost(h) || !ValidHost(h) || rest != "" && !validRepository(v.Value) {
		return false
	}
	s.chartRegistry = true
	f := Finding{Dir: s.dir, Base: v.Value, PrefixLen: len(h), Host: CanonicalHost(h), Partial: true}
	t, prefix, ok := s.opt.Mapping.Find(f.Host, rest)
	switch {
	case s.opt.Mapping.below(f.Host, rest):
		f.Reason = ReasonPrefixRule
	case !ok:
		f.Reason = ReasonNoMapping
	case t == "":
		f.Reason = ReasonExcluded
	case f.Host == DockerHub && rest == "":
		f.Reason = ReasonDockerHubRegistry
	}
	start := len(s.findings)
	var wanted []edit
	defer func() {
		r := reader{finding: -1, edits: wanted}
		if len(s.findings) > start {
			r.finding = start
		}
		s.read(r, v)
	}()
	if f.Reason != "" {
		s.findings = append(s.findings, f)
		return true
	}
	if prefix != "" {
		f.PrefixLen += 1 + len(prefix)
	}
	e := edit{node: v, k: f.PrefixLen, repl: t}
	ok, err := s.text.locate(&e)
	if err != nil {
		s.err = err
		return true
	}
	if !ok {
		f.Reason = ReasonEscaped
		s.findings = append(s.findings, f)
		return true
	}
	f.Target = t
	s.findings = append(s.findings, f)
	wanted = []edit{e}
	return true
}

// references reports the reference strings of a mapping that are found by
// their key: a camelCase key ending in Image (linkerd controllerImage), and
// any key of an image or images mapping that is no image itself (cubefs
// image.server, keda images.operator with a shared images.tag).
//
// A reference without a host in a map with a registry key is not given
// docker.io: images: {registry: quay.io, operator: org/operator:v1} may
// render as {{ .registry }}/{{ .operator }}.
func (s *scanner) references(n *yaml.Node, fields map[string]*yaml.Node, key string, isImage bool) {
	children := !isImage && (key == "image" || key == "images")
	_, nearRegistry := registryOf(fields)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i].Value
		switch {
		case k != "image" && imageLike(k):
			s.reference(n.Content[i+1], nil, nearRegistry)
		case children && !imageKeys[k] && k != "name" && k != "hub" && k != "defaultRegistry":
			s.reference(n.Content[i+1], fields["tag"], nearRegistry)
		}
	}
}

// reference reports a string found by its key when it is a reference: one
// with a registry host, or one with a tag or digest. A bare word is not.
func (s *scanner) reference(n, tag *yaml.Node, nearRegistry bool) {
	v := strScalar(resolve(n))
	if v == nil || v.Value == "" {
		return
	}
	if _, _, ok := splitHost(v.Value); !ok {
		if _, t, d := SplitReference(v.Value); t == "" && d == "" {
			return
		}
	}
	s.imageNear(map[string]*yaml.Node{"image": v, "tag": tag}, "", v, nearRegistry)
}

// registryOf returns the node a mapping takes its registry from and whether
// the mapping has a registry key at all, even an empty one. Istio names it
// hub; kyverno falls back to defaultRegistry when registry is empty.
func registryOf(fields map[string]*yaml.Node) (*yaml.Node, bool) {
	has := false
	for _, k := range []string{"registry", "hub", "defaultRegistry"} {
		v, ok := fields[k]
		if !ok || k != "registry" && v.Kind != yaml.ScalarNode {
			continue
		}
		has = true
		if n := strScalar(v); n != nil && n.Value != "" {
			return n, true
		}
	}
	return strScalar(fields["registry"]), has
}

// skip records a value that is not rewritten; it has no tag of its own.
func (s *scanner) skip(base, host, reason string) {
	s.findings = append(s.findings, Finding{Dir: s.dir, Base: base, Reason: reason, Host: host})
}

func joinRegistry(registry, repo string) string {
	if registry == "" {
		return repo
	}
	return registry + "/" + repo
}

func suffix(tag, digest string) string {
	var b strings.Builder
	if tag != "" {
		b.WriteString(":" + tag)
	}
	if digest != "" {
		b.WriteString("@" + digest)
	}
	return b.String()
}

// edit replaces the first k bytes of a scalar's value with repl.
type edit struct {
	node *yaml.Node
	k    int
	repl string
	off  int // byte offset of the value in the source, set by locate
}

// source is a YAML text with the byte offset of every line, counted the way
// yaml.v3 counts lines.
type source struct {
	b          []byte
	lineStarts []int
	// marks holds, per line longer than markEvery characters, the byte
	// offset of every markEvery-th character, so that finding a column
	// decodes at most markEvery characters however long the line is.
	marks map[int][]int
}

const markEvery = 256

func newSource(b []byte) *source {
	starts := []int{0}
	for i := 0; i < len(b); {
		switch {
		case b[i] == '\r' && i+1 < len(b) && b[i+1] == '\n':
			i += 2
		case b[i] == '\n' || b[i] == '\r':
			i++
		case bytes.HasPrefix(b[i:], []byte("\u0085")), bytes.HasPrefix(b[i:], []byte("\u2028")), bytes.HasPrefix(b[i:], []byte("\u2029")):
			_, size := utf8.DecodeRune(b[i:])
			i += size
		default:
			i++
			continue
		}
		starts = append(starts, i)
	}
	return &source{b: b, lineStarts: starts}
}

// valueOffset returns the byte offset where the value of a scalar node starts,
// past an anchor, a tag and an opening quote.
func (s *source) valueOffset(n *yaml.Node) (int, bool) {
	if n.Line < 1 || n.Line > len(s.lineStarts) {
		return 0, false
	}
	off, ok := s.column(n.Line-1, n.Column-1)
	if !ok {
		return 0, false
	}
	for off < len(s.b) && (s.b[off] == '&' || s.b[off] == '!') {
		for off < len(s.b) && s.b[off] != ' ' && s.b[off] != '\t' {
			off++
		}
		for off < len(s.b) && (s.b[off] == ' ' || s.b[off] == '\t') {
			off++
		}
	}
	if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
		off++
	}
	return off, off <= len(s.b)
}

// column returns the byte offset of character col of line i, counted from 0;
// yaml.v3 counts columns in characters, not bytes.
func (s *source) column(i, col int) (int, bool) {
	off := s.lineStarts[i]
	if col >= markEvery {
		marks := s.lineMarks(i)
		k := min(col/markEvery, len(marks))
		if k > 0 {
			off = marks[k-1]
			col -= k * markEvery
		}
	}
	for ; col > 0; col-- {
		if off >= len(s.b) {
			return 0, false
		}
		_, size := utf8.DecodeRune(s.b[off:])
		off += size
	}
	return off, true
}

// lineMarks returns the offsets of characters markEvery, 2*markEvery, ...
// of line i, decoding the line once.
func (s *source) lineMarks(i int) []int {
	if m, ok := s.marks[i]; ok {
		return m
	}
	end := len(s.b)
	if i+1 < len(s.lineStarts) {
		end = s.lineStarts[i+1]
	}
	var marks []int
	for off, c := s.lineStarts[i], 0; off < end; c++ {
		if c > 0 && c%markEvery == 0 {
			marks = append(marks, off)
		}
		_, size := utf8.DecodeRune(s.b[off:])
		off += size
	}
	if s.marks == nil {
		s.marks = map[int][]int{}
	}
	s.marks[i] = marks
	return marks
}

// locate sets the offset of an edit and checks that the source holds the
// value's text there. ok is false when a quoted value spells its start with
// escape sequences; an error means the position does not hold the value.
func (s *source) locate(e *edit) (ok bool, err error) {
	off, found := s.valueOffset(e.node)
	v := e.node.Value
	m := e.k
	if m == 0 {
		m = len(v)
		if i := strings.IndexAny(v, "/:@"); i >= 0 {
			m = i
		}
	}
	if found && off+m <= len(s.b) && string(s.b[off:off+m]) == v[:m] {
		e.off = off
		return true, nil
	}
	if e.node.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
		return false, nil
	}
	return false, fmt.Errorf("line %d column %d: source text does not match the value %q", e.node.Line, e.node.Column, v)
}

// splices turns located edits into splices of the file the source starts at
// byte base of. Edits of the same value are deduplicated; overlapping edits
// are an error.
func (s *source) splices(edits []edit, base int) ([]Splice, error) {
	byOff := map[int]edit{}
	for _, e := range edits {
		if o, dup := byOff[e.off]; dup {
			if o.k != e.k || o.repl != e.repl {
				return nil, fmt.Errorf("line %d: conflicting rewrites of one value", e.node.Line)
			}
			continue
		}
		byOff[e.off] = e
	}
	uniq := make([]edit, 0, len(byOff))
	for _, e := range byOff {
		uniq = append(uniq, e)
	}
	sort.Slice(uniq, func(i, j int) bool { return uniq[i].off < uniq[j].off })
	var out []Splice
	pos := 0
	for _, e := range uniq {
		if e.off < pos {
			return nil, fmt.Errorf("line %d: overlapping rewrites", e.node.Line)
		}
		out = append(out, Splice{Off: base + e.off, Len: e.k, Repl: e.repl})
		pos = e.off + e.k
	}
	return out, nil
}
