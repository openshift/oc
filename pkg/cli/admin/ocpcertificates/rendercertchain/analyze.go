package rendercertchain

import (
	"fmt"
	"hash/fnv"
	"sort"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkiv1 "github.com/openshift/api/pki/v1"
)

// nodeID derives a deterministic, mermaid-safe identifier from a Kubernetes
// object name. Names that need sanitizing get a short digest appended so two
// different names cannot collapse onto one node.
func nodeID(prefix, name string) string {
	var sb strings.Builder
	sanitized := false
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			sb.WriteRune(r)
		default:
			sb.WriteByte('_')
			sanitized = true
		}
	}
	id := prefix + "_" + sb.String()
	if sanitized {
		h := fnv.New32a()
		_, _ = h.Write([]byte(name))
		id = fmt.Sprintf("%s_%06x", id, h.Sum32()&0xffffff)
	}
	return id
}

// state is the derived rotation state of one definition or instance.
type state struct {
	stage   Stage
	stalled bool
	notes   []string
}

// ---------------------------------------------------------------------------
// lag analysis
// ---------------------------------------------------------------------------

// signerLagReasons lists every observable downstream of defName that has not
// yet absorbed the definition's current signing certificate.
func (b *builder) signerLagReasons(defName string) []string {
	latest := latestSigner(b.signersByDef[defName])
	if latest == nil {
		return nil
	}
	tp := signerThumbprint(latest)
	var reasons []string

	for _, bundleDefName := range b.bundleDefsBySignerDef[defName] {
		cb := latestBundle(b.bundlesByDef[bundleDefName])
		if cb == nil {
			reasons = append(reasons, fmt.Sprintf("CABundleDefinition/%s has no observed CABundle", bundleDefName))
			continue
		}
		if tp != "" && !bundleThumbprints(cb).Has(string(tp)) {
			reasons = append(reasons, fmt.Sprintf("CABundle/%s has not absorbed %s", cb.Name, latest.Name))
		}
	}
	for _, leafDefName := range b.leafDefsBySignerDef[defName] {
		lc := latestLeaf(b.leavesByDef[leafDefName])
		if lc == nil {
			reasons = append(reasons, fmt.Sprintf("LeafCertificateDefinition/%s has no observed LeafCertificate", leafDefName))
			continue
		}
		if tp != "" && leafIssuerThumbprint(lc) != tp {
			reasons = append(reasons, fmt.Sprintf("LeafCertificate/%s is not issued by %s", lc.Name, latest.Name))
		}
	}
	for _, childDefName := range b.signerDefsByIssuerDef[defName] {
		sc := latestSigner(b.signersByDef[childDefName])
		if sc == nil {
			reasons = append(reasons, fmt.Sprintf("SigningCertificateDefinition/%s has no observed SigningCertificate", childDefName))
			continue
		}
		if tp != "" && signerIssuerThumbprint(sc) != tp {
			reasons = append(reasons, fmt.Sprintf("SigningCertificate/%s is not issued by %s", sc.Name, latest.Name))
		}
	}
	return reasons
}

// bundleLagReasons lists every declared source of defName that is missing from
// the definition's current CABundle. ConfigMap sources are not reported: their
// contents are not observable through pki.openshift.io/v1.
func (b *builder) bundleLagReasons(defName string) []string {
	cb := latestBundle(b.bundlesByDef[defName])
	def := b.bundleDefs[defName]
	if cb == nil || def == nil || def.Spec == nil {
		return nil
	}
	have := bundleThumbprints(cb)

	var reasons []string
	for _, src := range def.Spec.Sources {
		switch src.Type {
		case pkiv1.CABundleDefinitionSourceTypeSigningCertificateDefinition:
			if src.SigningCertificateDefinition == nil {
				continue
			}
			name := src.SigningCertificateDefinition.Name
			sc := latestSigner(b.signersByDef[name])
			if sc == nil {
				reasons = append(reasons, fmt.Sprintf("source SigningCertificateDefinition/%s has no observed SigningCertificate", name))
				continue
			}
			if tp := signerThumbprint(sc); tp != "" && !have.Has(string(tp)) {
				reasons = append(reasons, fmt.Sprintf("does not contain %s", sc.Name))
			}
		case pkiv1.CABundleDefinitionSourceTypeCABundleDefinition:
			if src.CABundleDefinition == nil {
				continue
			}
			name := src.CABundleDefinition.Name
			nested := latestBundle(b.bundlesByDef[name])
			if nested == nil {
				reasons = append(reasons, fmt.Sprintf("source CABundleDefinition/%s has no observed CABundle", name))
				continue
			}
			if missing := bundleThumbprints(nested).Difference(have); missing.Len() > 0 {
				reasons = append(reasons, fmt.Sprintf("missing %d certificate(s) aggregated from %s", missing.Len(), nested.Name))
			}
		}
	}
	return reasons
}

// leafLagReasons reports whether the definition's current leaf certificate was
// issued by the current certificate of its declared signer.
func (b *builder) leafLagReasons(defName string) []string {
	lc := latestLeaf(b.leavesByDef[defName])
	def := b.leafDefs[defName]
	if lc == nil || def == nil || def.Spec == nil || def.Spec.SigningCertificateDefinition == nil {
		return nil
	}
	signerDefName := def.Spec.SigningCertificateDefinition.Name
	sc := latestSigner(b.signersByDef[signerDefName])
	if sc == nil {
		return []string{fmt.Sprintf("issuing SigningCertificateDefinition/%s has no observed SigningCertificate", signerDefName)}
	}
	if lc.Status == nil || lc.Status.Issuer == nil {
		return []string{"issuer has not been verified yet"}
	}
	if tp := signerThumbprint(sc); tp != "" && leafIssuerThumbprint(lc) != tp {
		return []string{fmt.Sprintf("issued by a superseded certificate of SigningCertificateDefinition/%s", signerDefName)}
	}
	return nil
}

// stageFor maps an ordinal plus a lag verdict onto a rotation stage. Ordinal 0
// is the first material ever published for a definition, so it is Original
// whether or not downstreams have caught up; a lag there is reported as a
// stall instead, because no rotation is in flight.
func stageFor(ordinal int64, lagging bool) Stage {
	switch {
	case ordinal == 0:
		return StageOriginal
	case lagging:
		return StageInProgress
	default:
		return StageCompleted
	}
}

// skippedOrdinalNote reports ordinals the definition handed out but for which
// no object is present. That is the signature of a create that never
// succeeded, or of an instance that was deleted.
func skippedOrdinalNote(kind string, next, latest int64) string {
	if latest < 0 || next <= latest+1 {
		return ""
	}
	if next == latest+2 {
		return fmt.Sprintf("ordinal %d was allocated but no %s was observed for it", latest+1, kind)
	}
	return fmt.Sprintf("ordinals %d-%d were allocated but no %s was observed for them", latest+1, next-1, kind)
}

// ---------------------------------------------------------------------------
// definition layer
// ---------------------------------------------------------------------------

func (b *builder) addDefinitionLayer(g *Graph) {
	for _, name := range sortedKeys(b.signerDefs) {
		def := b.signerDefs[name]
		instances := b.signersByDef[name]
		latest := latestSigner(instances)

		n := &Node{
			ID:      nodeID("scd", name),
			Kind:    KindSigningCertificateDefinition,
			Name:    name,
			Ordinal: -1,
		}
		if def.Spec != nil && def.Spec.Secret != nil {
			n.Detail = append(n.Detail, fmt.Sprintf("secret %s/%s", def.Spec.Secret.Namespace, def.Spec.Secret.Name))
		}
		if def.Spec == nil || def.Spec.Issuer == nil {
			n.Detail = append(n.Detail, "self-signed root")
		}

		var nextOrdinal int64
		var conditions []metav1.Condition
		if def.Status != nil {
			nextOrdinal = def.Status.NextSigningCertificateOrdinal
			conditions = def.Status.Conditions
		}

		if latest == nil {
			n.Stage = StageUnobserved
			n.Stalled = true
			n.Notes = append(n.Notes, "no SigningCertificate observed")
		} else {
			ordinal := b.signerOrdinal[latest.Name]
			lag := b.signerLagReasons(name)
			n.Stage = stageFor(ordinal, len(lag) > 0)
			n.Detail = append(n.Detail, fmt.Sprintf("current ordinal %d", ordinal))
			if latest.Spec != nil && latest.Spec.Algorithm != "" {
				n.Detail = append(n.Detail, latest.Spec.Algorithm)
			}
			n.Detail = append(n.Detail, fmt.Sprintf("%d observed, %d rotation(s)", len(instances), rotationCount(ordinal)))
			n.Notes = append(n.Notes, lag...)
			if n.Stage == StageOriginal && len(lag) > 0 {
				n.Stalled = true
			}
			if note := skippedOrdinalNote("SigningCertificate", nextOrdinal, ordinal); note != "" {
				n.Notes = append(n.Notes, note)
				n.Stalled = true
			}
		}
		if problems := problemConditions(conditions); len(problems) > 0 {
			n.Notes = append(n.Notes, problems...)
			n.Stalled = true
		}
		g.addNode(n)
	}

	for _, name := range sortedKeys(b.bundleDefs) {
		def := b.bundleDefs[name]
		instances := b.bundlesByDef[name]
		latest := latestBundle(instances)

		n := &Node{
			ID:      nodeID("cbd", name),
			Kind:    KindCABundleDefinition,
			Name:    name,
			Ordinal: -1,
		}
		if def.Spec != nil && def.Spec.ConfigMap != nil {
			n.Detail = append(n.Detail, fmt.Sprintf("configmap %s/%s", def.Spec.ConfigMap.Namespace, def.Spec.ConfigMap.Name))
		}
		if def.Spec != nil {
			n.Detail = append(n.Detail, fmt.Sprintf("%d declared source(s)", len(def.Spec.Sources)))
		}

		var nextOrdinal int64
		var conditions []metav1.Condition
		if def.Status != nil {
			nextOrdinal = def.Status.NextCABundleOrdinal
			conditions = def.Status.Conditions
		}

		if latest == nil {
			n.Stage = StageUnobserved
			n.Stalled = true
			n.Notes = append(n.Notes, "no CABundle observed")
		} else {
			ordinal := b.bundleOrdinal[latest.Name]
			lag := b.bundleLagReasons(name)
			n.Stage = stageFor(ordinal, len(lag) > 0)
			n.Detail = append(n.Detail, fmt.Sprintf("current ordinal %d", ordinal))
			if latest.Spec != nil {
				n.Detail = append(n.Detail, fmt.Sprintf("%d certificate(s)", len(latest.Spec.CertificateThumbprints)))
			}
			n.Detail = append(n.Detail, fmt.Sprintf("%d observed, %d rotation(s)", len(instances), rotationCount(ordinal)))
			n.Notes = append(n.Notes, lag...)
			if n.Stage == StageOriginal && len(lag) > 0 {
				n.Stalled = true
			}
			if note := skippedOrdinalNote("CABundle", nextOrdinal, ordinal); note != "" {
				n.Notes = append(n.Notes, note)
				n.Stalled = true
			}
		}
		if problems := problemConditions(conditions); len(problems) > 0 {
			n.Notes = append(n.Notes, problems...)
			n.Stalled = true
		}
		g.addNode(n)
	}

	for _, name := range sortedKeys(b.leafDefs) {
		def := b.leafDefs[name]
		instances := b.leavesByDef[name]
		latest := latestLeaf(instances)

		n := &Node{
			ID:      nodeID("lcd", name),
			Kind:    KindLeafCertificateDefinition,
			Name:    name,
			Ordinal: -1,
		}
		if def.Spec != nil && def.Spec.Secret != nil {
			n.Detail = append(n.Detail, fmt.Sprintf("secret %s/%s", def.Spec.Secret.Namespace, def.Spec.Secret.Name))
		}

		var nextOrdinal int64
		var conditions []metav1.Condition
		if def.Status != nil {
			nextOrdinal = def.Status.NextLeafCertificateOrdinal
			conditions = def.Status.Conditions
		}

		if latest == nil {
			n.Stage = StageUnobserved
			n.Stalled = true
			n.Notes = append(n.Notes, "no LeafCertificate observed")
		} else {
			ordinal := b.leafOrdinal[latest.Name]
			lag := b.leafLagReasons(name)
			n.Stage = stageFor(ordinal, len(lag) > 0)
			n.Detail = append(n.Detail, fmt.Sprintf("current ordinal %d", ordinal))
			if latest.Spec != nil && latest.Spec.Algorithm != "" {
				n.Detail = append(n.Detail, latest.Spec.Algorithm)
			}
			n.Detail = append(n.Detail, fmt.Sprintf("%d observed, %d rotation(s)", len(instances), rotationCount(ordinal)))
			n.Notes = append(n.Notes, lag...)
			if n.Stage == StageOriginal && len(lag) > 0 {
				n.Stalled = true
			}
			if note := skippedOrdinalNote("LeafCertificate", nextOrdinal, ordinal); note != "" {
				n.Notes = append(n.Notes, note)
				n.Stalled = true
			}
		}
		if problems := problemConditions(conditions); len(problems) > 0 {
			n.Notes = append(n.Notes, problems...)
			n.Stalled = true
		}
		g.addNode(n)
	}

	b.addDefinitionEdges(g)
}

func (b *builder) addDefinitionEdges(g *Graph) {
	// signer -> signer, via the declared issuer.
	for _, name := range sortedKeys(b.signerDefs) {
		def := b.signerDefs[name]
		if def.Spec == nil || def.Spec.Issuer == nil || def.Spec.Issuer.Name == "" {
			continue
		}
		issuer := def.Spec.Issuer.Name
		style := EdgeDeclared
		parent, child := latestSigner(b.signersByDef[issuer]), latestSigner(b.signersByDef[name])
		if tp := signerThumbprint(parent); tp != "" && signerIssuerThumbprint(child) == tp {
			style = EdgeObserved
		}
		if !g.has(nodeID("scd", issuer)) {
			g.Warnings = append(g.Warnings, fmt.Sprintf("SigningCertificateDefinition/%s declares unknown issuer %q", name, issuer))
			continue
		}
		g.addEdge(nodeID("scd", issuer), nodeID("scd", name), "issues", style)
	}

	// sources -> bundle.
	for _, name := range sortedKeys(b.bundleDefs) {
		def := b.bundleDefs[name]
		if def.Spec == nil {
			continue
		}
		target := nodeID("cbd", name)
		current := latestBundle(b.bundlesByDef[name])
		have := bundleThumbprints(current)

		for _, src := range def.Spec.Sources {
			switch src.Type {
			case pkiv1.CABundleDefinitionSourceTypeSigningCertificateDefinition:
				if src.SigningCertificateDefinition == nil {
					continue
				}
				from := src.SigningCertificateDefinition.Name
				style := EdgeDeclared
				if tp := signerThumbprint(latestSigner(b.signersByDef[from])); tp != "" && have.Has(string(tp)) {
					style = EdgeObserved
				}
				if !g.has(nodeID("scd", from)) {
					g.Warnings = append(g.Warnings, fmt.Sprintf("CABundleDefinition/%s sources unknown SigningCertificateDefinition %q", name, from))
					continue
				}
				g.addEdge(nodeID("scd", from), target, "trusts", style)
			case pkiv1.CABundleDefinitionSourceTypeCABundleDefinition:
				if src.CABundleDefinition == nil {
					continue
				}
				from := src.CABundleDefinition.Name
				style := EdgeDeclared
				nested := bundleThumbprints(latestBundle(b.bundlesByDef[from]))
				if nested.Len() > 0 && nested.Difference(have).Len() == 0 {
					style = EdgeObserved
				}
				if !g.has(nodeID("cbd", from)) {
					g.Warnings = append(g.Warnings, fmt.Sprintf("CABundleDefinition/%s sources unknown CABundleDefinition %q", name, from))
					continue
				}
				g.addEdge(nodeID("cbd", from), target, "aggregates", style)
			case pkiv1.CABundleDefinitionSourceTypeConfigMap:
				if src.ConfigMap == nil {
					continue
				}
				ref := src.ConfigMap.Namespace + "/" + src.ConfigMap.Name
				cm := g.addNode(&Node{
					ID:      nodeID("cm", ref),
					Kind:    KindConfigMap,
					Name:    ref,
					Ordinal: -1,
					Stage:   StageUnobserved,
					Detail:  []string{"user-supplied CA"},
					Notes:   []string{"contents are not observable through pki.openshift.io/v1"},
				})
				g.addEdge(cm.ID, target, "contributes", EdgeDeclared)
			}
		}
	}

	// signer -> leaf.
	for _, name := range sortedKeys(b.leafDefs) {
		def := b.leafDefs[name]
		if def.Spec == nil || def.Spec.SigningCertificateDefinition == nil {
			continue
		}
		from := def.Spec.SigningCertificateDefinition.Name
		style := EdgeDeclared
		if tp := signerThumbprint(latestSigner(b.signersByDef[from])); tp != "" && leafIssuerThumbprint(latestLeaf(b.leavesByDef[name])) == tp {
			style = EdgeObserved
		}
		if !g.has(nodeID("scd", from)) {
			g.Warnings = append(g.Warnings, fmt.Sprintf("LeafCertificateDefinition/%s is issued by unknown SigningCertificateDefinition %q", name, from))
			continue
		}
		g.addEdge(nodeID("scd", from), nodeID("lcd", name), "issues", style)
	}
}

func rotationCount(latestOrdinal int64) int64 {
	if latestOrdinal < 0 {
		return 0
	}
	return latestOrdinal
}

func sortedKeys[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
