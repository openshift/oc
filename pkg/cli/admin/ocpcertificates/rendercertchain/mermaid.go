package rendercertchain

import (
	"fmt"
	"io"
	"strings"
)

// Stage colors. These are the Okabe-Ito colorblind-safe values required by the
// feature description.
const (
	// colorOriginal is R000 G000 B000.
	colorOriginal = "#000000"
	// colorSuperseded is R230 G159 B000.
	colorSuperseded = "#E69F00"
	// colorInProgress is R086 G180 B233.
	colorInProgress = "#56B4E9"
	// colorCompleted is R000 G158 B115.
	colorCompleted = "#009E73"

	// colorUnobserved is not part of the required scheme. It marks a declared
	// relationship or definition for which nothing has been observed.
	colorUnobserved = "#F2F2F2"
	// colorStalled outlines nodes that need attention. R213 G094 B000.
	colorStalled = "#D55E00"
)

var stageClass = map[Stage]string{
	StageOriginal:   "original",
	StageSuperseded: "superseded",
	StageInProgress: "inprogress",
	StageCompleted:  "completed",
	StageUnobserved: "unobserved",
}

// layerSpec is a horizontal band of one API kind. Grouping by kind keeps like
// objects together so the diagram reads as "signers, then bundles, then
// leaves" rather than as a free-form graph.
type layerSpec struct {
	id    string
	title string
	kinds []NodeKind
	// ranked pins this layer into the top-to-bottom band order with an
	// invisible edge. Unranked layers float wherever dagre puts them.
	ranked bool
}

// pkiLayers is both the declaration order and, for the ranked entries, the
// top-to-bottom band order.
//
// The external layer is deliberately unranked. A ConfigMap is a bundle
// *source*, so it belongs on the same rank as the signers; pinning it into the
// sequence instead forces an extra rank and roughly doubles the diagram height
// for no added meaning. Verified against mermaid-cli 12.2.0.
var pkiLayers = []layerSpec{
	{
		id:     "pki_layer_bundles",
		title:  "CA Bundles",
		kinds:  []NodeKind{KindCABundleDefinition, KindCABundle},
		ranked: true,
	},
	{
		id:     "pki_layer_signers",
		title:  "Signer Certificates",
		kinds:  []NodeKind{KindSigningCertificateDefinition, KindSigningCertificate},
		ranked: true,
	},
	{
		id:     "pki_layer_leaves",
		title:  "Leaf Certificates",
		kinds:  []NodeKind{KindLeafCertificateDefinition, KindLeafCertificate},
		ranked: true,
	},
	{
		id:    "pki_layer_external",
		title: "External / User-supplied",
		kinds: []NodeKind{KindConfigMap},
	},
	{
		// Also unranked, and kept separate from the external band: an
		// unattributed certificate is not known to be user-supplied, it is
		// simply unexplained. Folding the two together would assert an
		// origin the observation API does not support.
		id:    "pki_layer_unattributed",
		title: "Unattributed",
		kinds: []NodeKind{KindUnattributedCertificate},
	},
}

// layerOfKind maps each node kind to the layer that holds it.
var layerOfKind = func() map[NodeKind]string {
	m := map[NodeKind]string{}
	for _, l := range pkiLayers {
		for _, k := range l.kinds {
			m[k] = l.id
		}
	}
	return m
}()

// layerStyle keeps the band outlines neutral. Mermaid otherwise assigns each
// subgraph a saturated fill from its own palette, which collides with the
// Okabe-Ito stage colors the nodes carry.
const layerStyle = "fill:#FFFFFF,stroke:#9E9E9E,stroke-dasharray: 5 4"

// groupStyle outlines a single definition's instances inside a layer. Solid
// and lighter than layerStyle so the nesting reads as band > definition.
const groupStyle = "fill:#FFFFFF,stroke:#C8C8C8"

const classDefs = `  classDef original fill:` + colorOriginal + `,stroke:#000000,color:#FFFFFF;
  classDef superseded fill:` + colorSuperseded + `,stroke:#8A6000,color:#000000;
  classDef inprogress fill:` + colorInProgress + `,stroke:#2B6E92,color:#000000;
  classDef completed fill:` + colorCompleted + `,stroke:#006146,color:#FFFFFF;
  classDef unobserved fill:` + colorUnobserved + `,stroke:#9E9E9E,color:#303030,stroke-dasharray: 4 3;
  classDef legend fill:#FFFFFF,stroke:#9E9E9E,color:#303030;
`

// RenderMermaid writes the graph as a mermaid flowchart.
func RenderMermaid(w io.Writer, g *Graph, view View, legend bool) error {
	var sb strings.Builder

	// Set mermaid's label wrapping explicitly. The default (~200px) re-wraps
	// our labels a second time and breaks inside tokens: a timestamp renders
	// as "2026-01-" / "02T03:04:05Z" and an object name splits across three
	// lines.
	//
	// 300 is the measured sweet spot, not a guess. Against a 47-node live
	// cluster the chain view renders 7593x3597 at 500 and 5872x3951 at 300 --
	// 23% narrower for 10% taller, which is the trade worth making because
	// the bands lay nodes out in a row and width is what overflows. Below 300
	// it keeps narrowing but the return drops (5504 at 250). At 300 every
	// timestamp and thumbprint still renders on one line, and long object
	// names break at a hyphen rather than mid-token.
	//
	// Verified against mermaid-cli 12.2.0; the directive must precede the
	// diagram type or it is ignored.
	sb.WriteString("%%{init: {'flowchart': {'wrappingWidth': 300}}}%%\n")
	sb.WriteString("%% Generated by 'oc adm ocp-certificates render-cert-chain'.\n")
	sb.WriteString(fmt.Sprintf("%%%% view: %s\n", view))
	sb.WriteString("%% Source: pki.openshift.io/v1 observation API.\n")
	sb.WriteString("%% A completed rotation means the operator published the new material.\n")
	sb.WriteString("%% It does NOT mean peer consumers have reloaded it: pki.openshift.io/v1\n")
	sb.WriteString("%% has no consumer progression gates.\n")
	// TB stacks the kind layers as horizontal bands. LR would turn them into
	// side-by-side columns, which reads worse once a band holds more than two
	// or three definitions.
	sb.WriteString("flowchart TB\n")
	sb.WriteString(classDefs)

	if len(g.Nodes) == 0 {
		sb.WriteString("  empty[\"no pki.openshift.io/v1 resources observed\"]:::unobserved\n")
		_, err := io.WriteString(w, sb.String())
		return err
	}

	grouped := map[string]bool{}
	for _, grp := range g.Groups {
		for _, id := range grp.NodeIDs {
			grouped[id] = true
		}
	}

	// Bucket every group and every ungrouped node into its kind's layer. A
	// group holds instances of a single definition, so its first resolvable
	// member decides the layer for the whole group.
	layerGroups := map[string][]*Group{}
	layerNodes := map[string][]*Node{}
	var unlayered []*Node

	for _, grp := range g.Groups {
		layerID := ""
		for _, id := range grp.NodeIDs {
			if n := g.byID[id]; n != nil {
				if layerID = layerOfKind[n.Kind]; layerID != "" {
					break
				}
			}
		}
		if layerID == "" {
			// No recognizable kind: emit the group at the top level rather
			// than silently dropping it.
			layerGroups[""] = append(layerGroups[""], grp)
			continue
		}
		layerGroups[layerID] = append(layerGroups[layerID], grp)
	}

	for _, n := range g.Nodes {
		if grouped[n.ID] {
			continue
		}
		layerID := layerOfKind[n.Kind]
		if layerID == "" {
			unlayered = append(unlayered, n)
			continue
		}
		layerNodes[layerID] = append(layerNodes[layerID], n)
	}

	for _, n := range unlayered {
		sb.WriteString("  " + declareNode(n) + "\n")
	}
	for _, grp := range layerGroups[""] {
		writeGroup(&sb, g, grp, "  ")
	}

	var rankedIDs []string
	var emittedIDs []string
	for _, l := range pkiLayers {
		groups, nodes := layerGroups[l.id], layerNodes[l.id]
		if len(groups) == 0 && len(nodes) == 0 {
			continue
		}
		sb.WriteString(fmt.Sprintf("  subgraph %s[%s]\n", l.id, quote(l.title)))
		sb.WriteString("    direction LR\n")
		for _, n := range nodes {
			sb.WriteString("    " + declareNode(n) + "\n")
		}
		for _, grp := range groups {
			writeGroup(&sb, g, grp, "    ")
		}
		sb.WriteString("  end\n")
		emittedIDs = append(emittedIDs, l.id)
		if l.ranked {
			rankedIDs = append(rankedIDs, l.id)
		}
	}

	for _, id := range emittedIDs {
		sb.WriteString(fmt.Sprintf("  style %s %s;\n", id, layerStyle))
	}
	for _, grp := range g.Groups {
		sb.WriteString(fmt.Sprintf("  style %s %s;\n", grp.ID, groupStyle))
	}

	// Invisible edges pin the bands into a fixed top-to-bottom order. Without
	// them dagre ranks the clusters purely to shorten edges, which scatters
	// the kinds and defeats the grouping.
	for i := 1; i < len(rankedIDs); i++ {
		sb.WriteString(fmt.Sprintf("  %s ~~~ %s\n", rankedIDs[i-1], rankedIDs[i]))
	}

	for _, n := range g.Nodes {
		if n.Stalled {
			sb.WriteString(fmt.Sprintf("  style %s stroke:%s,stroke-width:4px;\n", n.ID, colorStalled))
		}
	}

	for _, e := range g.Edges {
		sb.WriteString("  " + renderEdge(e) + "\n")
	}

	if legend {
		lastRanked := ""
		if len(rankedIDs) > 0 {
			lastRanked = rankedIDs[len(rankedIDs)-1]
		}
		sb.WriteString(renderLegend(lastRanked))
	}

	_, err := io.WriteString(w, sb.String())
	return err
}

func declareNode(n *Node) string {
	label := quote(nodeLabel(n))
	class := stageClass[n.Stage]
	if class == "" {
		class = "unobserved"
	}

	var shape string
	switch n.Kind {
	case KindSigningCertificateDefinition, KindSigningCertificate:
		shape = fmt.Sprintf("%s{{%s}}", n.ID, label)
	case KindCABundleDefinition, KindCABundle:
		shape = fmt.Sprintf("%s([%s])", n.ID, label)
	case KindConfigMap, KindUnattributedCertificate:
		shape = fmt.Sprintf("%s[/%s/]", n.ID, label)
	default:
		shape = fmt.Sprintf("%s[%s]", n.ID, label)
	}
	return shape + ":::" + class
}

func nodeLabel(n *Node) string {
	lines := []string{string(n.Kind), n.Name}
	lines = append(lines, n.Detail...)
	for _, note := range n.Notes {
		lines = append(lines, "⚠ "+note)
	}
	return strings.Join(lines, "<br/>")
}

func renderEdge(e *Edge) string {
	label := escape(e.Label)
	switch e.Style {
	case EdgeSuccession:
		return fmt.Sprintf("%s ==>|%s| %s", e.From, label, e.To)
	case EdgeDeclared, EdgeCurrent:
		return fmt.Sprintf("%s -.->|%s| %s", e.From, label, e.To)
	default:
		return fmt.Sprintf("%s -->|%s| %s", e.From, label, e.To)
	}
}

// writeGroup emits one definition's instances as a nested subgraph, indented
// to sit inside its kind layer.
func writeGroup(sb *strings.Builder, g *Graph, grp *Group, indent string) {
	sb.WriteString(fmt.Sprintf("%ssubgraph %s[%s]\n", indent, grp.ID, quote(grp.Title)))
	sb.WriteString(indent + "  direction LR\n")
	for _, id := range grp.NodeIDs {
		n := g.byID[id]
		if n == nil {
			continue
		}
		sb.WriteString(indent + "  " + declareNode(n) + "\n")
	}
	sb.WriteString(indent + "end\n")
}

// renderLegend emits the key. afterLayer, when set, pins the legend below the
// last kind layer with an invisible edge; otherwise dagre is free to drop it
// into the middle of the flow.
func renderLegend(afterLayer string) string {
	var sb strings.Builder
	sb.WriteString("  subgraph pki_legend[\"Legend\"]\n")
	sb.WriteString("    direction TB\n")
	sb.WriteString("    legend_original[\"Original: never rotated\"]:::original\n")
	sb.WriteString("    legend_superseded[\"Superseded: an earlier rotation\"]:::superseded\n")
	sb.WriteString("    legend_inprogress[\"In progress: current, downstream lagging\"]:::inprogress\n")
	sb.WriteString("    legend_completed[\"Completed: current, downstream caught up\"]:::completed\n")
	sb.WriteString("    legend_unobserved[\"Declared but not observed\"]:::unobserved\n")
	sb.WriteString("    legend_stalled[\"Thick outline: needs attention\"]:::legend\n")
	sb.WriteString("    legend_edges[\"solid = observed, dotted = declared only, thick = rotation\"]:::legend\n")
	sb.WriteString("  end\n")
	sb.WriteString(fmt.Sprintf("  style pki_legend %s;\n", layerStyle))
	sb.WriteString(fmt.Sprintf("  style legend_stalled stroke:%s,stroke-width:4px;\n", colorStalled))
	if afterLayer != "" {
		// Must follow the subgraph declaration: an edge that names an
		// undeclared id makes mermaid invent a plain node instead.
		sb.WriteString(fmt.Sprintf("  %s ~~~ pki_legend\n", afterLayer))
	}
	return sb.String()
}

// quote wraps a mermaid label in double quotes, escaping the characters that
// would otherwise terminate it.
func quote(s string) string {
	return `"` + escape(s) + `"`
}

func escape(s string) string {
	replacer := strings.NewReplacer(
		`"`, "#quot;",
		"\n", " ",
		"\r", " ",
		"|", "#124;",
	)
	return replacer.Replace(s)
}
