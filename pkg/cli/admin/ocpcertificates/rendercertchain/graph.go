package rendercertchain

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"

	pkiv1 "github.com/openshift/api/pki/v1"
)

// Stage is the rotation stage a node is in. The first four map directly onto
// the colors required by the feature description; Unobserved covers the case
// the color scheme does not name - a definition with no observed instance.
type Stage string

const (
	// StageUnobserved means a definition exists but no instance of it has been
	// observed. Nothing has been published for it yet.
	StageUnobserved Stage = "Unobserved"
	// StageOriginal means this is the first (ordinal 0) material for its
	// definition: it has never been rotated.
	StageOriginal Stage = "Original"
	// StageSuperseded means a newer instance of the same definition exists.
	StageSuperseded Stage = "Superseded"
	// StageInProgress means this is the current instance of a definition that
	// has rotated, and at least one observable downstream has not caught up.
	StageInProgress Stage = "InProgress"
	// StageCompleted means this is the current instance of a definition that
	// has rotated, and every observable downstream has caught up.
	//
	// It does NOT mean peer consumers have reloaded the material.
	// pki.openshift.io/v1 has no consumer progression gates, so consumer
	// adoption is not observable here.
	StageCompleted Stage = "Completed"
)

// NodeKind identifies which API kind a node was built from.
type NodeKind string

const (
	KindSigningCertificateDefinition NodeKind = "SigningCertificateDefinition"
	KindSigningCertificate           NodeKind = "SigningCertificate"
	KindCABundleDefinition           NodeKind = "CABundleDefinition"
	KindCABundle                     NodeKind = "CABundle"
	KindLeafCertificateDefinition    NodeKind = "LeafCertificateDefinition"
	KindLeafCertificate              NodeKind = "LeafCertificate"
	// KindConfigMap is a raw, user-supplied ConfigMap coalesced into a bundle.
	// Its contents are not observable through pki.openshift.io/v1.
	KindConfigMap NodeKind = "ConfigMap"
	// KindUnattributedCertificate is a certificate a CABundle carries that
	// nothing accounts for: status.sources has no entry for its thumbprint
	// and no observed SigningCertificate uniquely matches it. Rendering it
	// keeps the bundle's membership count honest. Drawing nothing would
	// understate what the cluster actually trusts.
	KindUnattributedCertificate NodeKind = "Certificate"
)

// EdgeStyle controls how an edge is drawn.
type EdgeStyle string

const (
	// EdgeObserved is a relationship the API reports as having happened.
	EdgeObserved EdgeStyle = "observed"
	// EdgeDeclared is a relationship a definition declares but which has not
	// (yet) been observed in the instance layer.
	EdgeDeclared EdgeStyle = "declared"
	// EdgeSuccession links consecutive ordinals of one definition.
	EdgeSuccession EdgeStyle = "succession"
	// EdgeCurrent links a definition to its current instance.
	EdgeCurrent EdgeStyle = "current"
)

// Node is one vertex of the rendered graph.
type Node struct {
	ID      string   `json:"id"`
	Kind    NodeKind `json:"kind"`
	Name    string   `json:"name"`
	Ordinal int64    `json:"ordinal"` // -1 for definitions and for raw ConfigMaps
	Stage   Stage    `json:"stage"`
	// Stalled marks a node that needs an operator's attention: a reported
	// problem condition, a skipped ordinal, or a downstream that has not
	// absorbed material that is not itself mid-rotation.
	Stalled bool `json:"stalled"`
	// Detail lines are rendered inside the node label.
	Detail []string `json:"detail,omitempty"`
	// Notes are rendered inside the node label, prefixed with a warning sign.
	Notes []string `json:"notes,omitempty"`
	// Group is the definition name an instance belongs to. Empty for
	// definition nodes.
	Group string `json:"group,omitempty"`
}

// Edge is one directed relationship between two nodes.
type Edge struct {
	From  string    `json:"from"`
	To    string    `json:"to"`
	Label string    `json:"label"`
	Style EdgeStyle `json:"style"`
}

// Group is a cluster of instance nodes belonging to one definition, rendered
// as a mermaid subgraph in the history view.
type Group struct {
	ID      string   `json:"id"`
	Title   string   `json:"title"`
	NodeIDs []string `json:"nodeIDs"`
}

// Graph is the renderable result of analyzing a Snapshot.
type Graph struct {
	Nodes  []*Node  `json:"nodes"`
	Edges  []*Edge  `json:"edges"`
	Groups []*Group `json:"groups,omitempty"`
	// Warnings are snapshot-level problems that do not belong to any one node.
	Warnings []string `json:"warnings,omitempty"`

	byID      map[string]*Node `json:"-"`
	seenEdges map[string]bool  `json:"-"`
}

// View selects which layer of the model to render.
type View string

const (
	// ViewChain renders the definition layer: the certificate chain itself.
	ViewChain View = "chain"
	// ViewHistory renders the instance layer: every observed rotation.
	ViewHistory View = "history"
	// ViewCombined renders both, linking each definition to its current
	// instance.
	ViewCombined View = "combined"
)

// BuildGraph analyzes a snapshot and produces the graph for the requested view.
func BuildGraph(snapshot *Snapshot, view View) *Graph {
	b := newBuilder(snapshot)
	g := &Graph{byID: map[string]*Node{}}

	if view == ViewChain || view == ViewCombined {
		b.addDefinitionLayer(g)
	}
	if view == ViewHistory || view == ViewCombined {
		b.addInstanceLayer(g)
	}
	if view == ViewCombined {
		b.linkDefinitionsToCurrent(g)
	}
	g.Warnings = append(g.Warnings, b.warnings...)
	return g
}

func (g *Graph) addNode(n *Node) *Node {
	if existing, ok := g.byID[n.ID]; ok {
		return existing
	}
	g.byID[n.ID] = n
	g.Nodes = append(g.Nodes, n)
	return n
}

func (g *Graph) has(id string) bool {
	_, ok := g.byID[id]
	return ok
}

// addEdge records an edge, skipping any edge whose endpoints are not both in
// the graph. That keeps each view self-contained. Duplicate edges are
// collapsed: a CABundle commonly lists the same source once per certificate.
func (g *Graph) addEdge(from, to, label string, style EdgeStyle) {
	if !g.has(from) || !g.has(to) {
		return
	}
	key := from + "\x00" + to + "\x00" + label
	if g.seenEdges == nil {
		g.seenEdges = map[string]bool{}
	}
	if g.seenEdges[key] {
		return
	}
	g.seenEdges[key] = true
	g.Edges = append(g.Edges, &Edge{From: from, To: to, Label: label, Style: style})
}

// builder holds the indexes derived once from a snapshot.
type builder struct {
	snapshot *Snapshot

	signerDefs map[string]*pkiv1.SigningCertificateDefinition
	bundleDefs map[string]*pkiv1.CABundleDefinition
	leafDefs   map[string]*pkiv1.LeafCertificateDefinition

	// instances for a definition, ascending by ordinal.
	signersByDef map[string][]*pkiv1.SigningCertificate
	bundlesByDef map[string][]*pkiv1.CABundle
	leavesByDef  map[string][]*pkiv1.LeafCertificate

	// reverse indexes over the declared (definition layer) edges.
	bundleDefsBySignerDef map[string][]string
	bundleDefsByBundleDef map[string][]string
	leafDefsBySignerDef   map[string][]string
	signerDefsByIssuerDef map[string][]string

	// ordinals, cached per definition.
	signerOrdinal map[string]int64 // object name -> ordinal
	bundleOrdinal map[string]int64
	leafOrdinal   map[string]int64

	warnings []string
}

func newBuilder(snapshot *Snapshot) *builder {
	b := &builder{
		snapshot:              snapshot,
		signerDefs:            map[string]*pkiv1.SigningCertificateDefinition{},
		bundleDefs:            map[string]*pkiv1.CABundleDefinition{},
		leafDefs:              map[string]*pkiv1.LeafCertificateDefinition{},
		signersByDef:          map[string][]*pkiv1.SigningCertificate{},
		bundlesByDef:          map[string][]*pkiv1.CABundle{},
		leavesByDef:           map[string][]*pkiv1.LeafCertificate{},
		bundleDefsBySignerDef: map[string][]string{},
		bundleDefsByBundleDef: map[string][]string{},
		leafDefsBySignerDef:   map[string][]string{},
		signerDefsByIssuerDef: map[string][]string{},
		signerOrdinal:         map[string]int64{},
		bundleOrdinal:         map[string]int64{},
		leafOrdinal:           map[string]int64{},
	}

	for i := range snapshot.SigningCertificateDefinitions {
		def := &snapshot.SigningCertificateDefinitions[i]
		b.signerDefs[def.Name] = def
		if def.Spec != nil && def.Spec.Issuer != nil && def.Spec.Issuer.Name != "" {
			issuer := def.Spec.Issuer.Name
			b.signerDefsByIssuerDef[issuer] = append(b.signerDefsByIssuerDef[issuer], def.Name)
		}
	}
	for i := range snapshot.CABundleDefinitions {
		def := &snapshot.CABundleDefinitions[i]
		b.bundleDefs[def.Name] = def
		if def.Spec == nil {
			continue
		}
		for _, src := range def.Spec.Sources {
			switch src.Type {
			case pkiv1.CABundleDefinitionSourceTypeSigningCertificateDefinition:
				if src.SigningCertificateDefinition != nil {
					name := src.SigningCertificateDefinition.Name
					b.bundleDefsBySignerDef[name] = append(b.bundleDefsBySignerDef[name], def.Name)
				}
			case pkiv1.CABundleDefinitionSourceTypeCABundleDefinition:
				if src.CABundleDefinition != nil {
					name := src.CABundleDefinition.Name
					b.bundleDefsByBundleDef[name] = append(b.bundleDefsByBundleDef[name], def.Name)
				}
			}
		}
	}
	for i := range snapshot.LeafCertificateDefinitions {
		def := &snapshot.LeafCertificateDefinitions[i]
		b.leafDefs[def.Name] = def
		if def.Spec != nil && def.Spec.SigningCertificateDefinition != nil {
			name := def.Spec.SigningCertificateDefinition.Name
			b.leafDefsBySignerDef[name] = append(b.leafDefsBySignerDef[name], def.Name)
		}
	}

	for i := range snapshot.SigningCertificates {
		obj := &snapshot.SigningCertificates[i]
		defName := ""
		if obj.Spec != nil && obj.Spec.SigningCertificateDefinition != nil {
			defName = obj.Spec.SigningCertificateDefinition.Name
		}
		if defName == "" {
			b.warnf("SigningCertificate %q does not reference a definition; skipped", obj.Name)
			continue
		}
		b.signerOrdinal[obj.Name] = b.ordinalOf("SigningCertificate", defName, obj.Name)
		b.signersByDef[defName] = append(b.signersByDef[defName], obj)
	}
	for i := range snapshot.CABundles {
		obj := &snapshot.CABundles[i]
		defName := ""
		if obj.Spec != nil && obj.Spec.CABundleDefinition != nil {
			defName = obj.Spec.CABundleDefinition.Name
		}
		if defName == "" {
			b.warnf("CABundle %q does not reference a definition; skipped", obj.Name)
			continue
		}
		b.bundleOrdinal[obj.Name] = b.ordinalOf("CABundle", defName, obj.Name)
		b.bundlesByDef[defName] = append(b.bundlesByDef[defName], obj)
	}
	for i := range snapshot.LeafCertificates {
		obj := &snapshot.LeafCertificates[i]
		defName := ""
		if obj.Spec != nil && obj.Spec.LeafCertificateDefinition != nil {
			defName = obj.Spec.LeafCertificateDefinition.Name
		}
		if defName == "" {
			b.warnf("LeafCertificate %q does not reference a definition; skipped", obj.Name)
			continue
		}
		b.leafOrdinal[obj.Name] = b.ordinalOf("LeafCertificate", defName, obj.Name)
		b.leavesByDef[defName] = append(b.leavesByDef[defName], obj)
	}

	for def := range b.signersByDef {
		objs := b.signersByDef[def]
		sort.SliceStable(objs, func(i, j int) bool {
			return b.signerOrdinal[objs[i].Name] < b.signerOrdinal[objs[j].Name]
		})
	}
	for def := range b.bundlesByDef {
		objs := b.bundlesByDef[def]
		sort.SliceStable(objs, func(i, j int) bool {
			return b.bundleOrdinal[objs[i].Name] < b.bundleOrdinal[objs[j].Name]
		})
	}
	for def := range b.leavesByDef {
		objs := b.leavesByDef[def]
		sort.SliceStable(objs, func(i, j int) bool {
			return b.leafOrdinal[objs[i].Name] < b.leafOrdinal[objs[j].Name]
		})
	}

	for _, m := range []map[string][]string{
		b.bundleDefsBySignerDef, b.bundleDefsByBundleDef,
		b.leafDefsBySignerDef, b.signerDefsByIssuerDef,
	} {
		for k := range m {
			sort.Strings(m[k])
		}
	}

	return b
}

func (b *builder) warnf(format string, args ...interface{}) {
	b.warnings = append(b.warnings, fmt.Sprintf(format, args...))
}

// ordinalOf parses the "{definition}-{N}" instance naming convention. An
// instance whose name does not follow it gets ordinal -1 and a warning: the
// renderer can still show it, but its position in the rotation history is
// unknown.
func (b *builder) ordinalOf(kind, definitionName, objName string) int64 {
	n, ok := parseOrdinal(definitionName, objName)
	if !ok {
		b.warnf("%s %q does not follow the %q-<ordinal> naming convention; its rotation order is unknown", kind, objName, definitionName)
		return -1
	}
	return n
}

// parseOrdinal reports whether objName has the exact form
// "{definitionName}-{N}" where N is a canonical non-negative decimal integer.
// Leading zeros and explicit signs are rejected, matching the producing
// controllers.
func parseOrdinal(definitionName, objName string) (int64, bool) {
	prefix := definitionName + "-"
	if !strings.HasPrefix(objName, prefix) {
		return 0, false
	}
	suffix := objName[len(prefix):]
	n, err := strconv.ParseInt(suffix, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	if strconv.FormatInt(n, 10) != suffix {
		return 0, false
	}
	return n, true
}

// ---------------------------------------------------------------------------
// accessors
// ---------------------------------------------------------------------------

func latestSigner(objs []*pkiv1.SigningCertificate) *pkiv1.SigningCertificate {
	if len(objs) == 0 {
		return nil
	}
	return objs[len(objs)-1]
}

func latestBundle(objs []*pkiv1.CABundle) *pkiv1.CABundle {
	if len(objs) == 0 {
		return nil
	}
	return objs[len(objs)-1]
}

func latestLeaf(objs []*pkiv1.LeafCertificate) *pkiv1.LeafCertificate {
	if len(objs) == 0 {
		return nil
	}
	return objs[len(objs)-1]
}

func signerThumbprint(obj *pkiv1.SigningCertificate) pkiv1.SHA256Digest {
	if obj == nil || obj.Spec == nil {
		return ""
	}
	return obj.Spec.Thumbprint
}

func leafIssuerThumbprint(obj *pkiv1.LeafCertificate) pkiv1.SHA256Digest {
	if obj == nil || obj.Status == nil || obj.Status.Issuer == nil {
		return ""
	}
	return obj.Status.Issuer.Thumbprint
}

func signerIssuerThumbprint(obj *pkiv1.SigningCertificate) pkiv1.SHA256Digest {
	if obj == nil || obj.Status == nil || obj.Status.Issuer == nil {
		return ""
	}
	return obj.Status.Issuer.Thumbprint
}

func bundleThumbprints(obj *pkiv1.CABundle) sets.Set[string] {
	out := sets.New[string]()
	if obj == nil || obj.Spec == nil {
		return out
	}
	for _, tp := range obj.Spec.CertificateThumbprints {
		out.Insert(string(tp))
	}
	return out
}

func shortDigest(d pkiv1.SHA256Digest) string {
	s := string(d)
	if len(s) <= 12 {
		return s
	}
	return s[:12]
}

// problemConditions returns the conditions that an operator should look at.
// Condition polarity is not expressed in the API, so types whose names are
// conventionally negative are reported when True and everything else when not
// True.
func problemConditions(conditions []metav1.Condition) []string {
	var out []string
	for _, c := range conditions {
		negative := false
		switch c.Type {
		case "Degraded", "Error", "Failing", "Stalled", "Invalid":
			negative = true
		}
		bad := (negative && c.Status == metav1.ConditionTrue) ||
			(!negative && c.Status != metav1.ConditionTrue)
		if !bad {
			continue
		}
		msg := fmt.Sprintf("%s=%s", c.Type, c.Status)
		if c.Reason != "" {
			msg += ": " + c.Reason
		}
		out = append(out, msg)
	}
	return out
}
