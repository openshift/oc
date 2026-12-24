package rendercertchain

import (
	"fmt"
	"sort"
	"time"

	pkiv1 "github.com/openshift/api/pki/v1"
)

// addInstanceLayer renders the observed rotation history: every
// SigningCertificate, CABundle and LeafCertificate, grouped by the definition
// that produced it and ordered by ordinal.
func (b *builder) addInstanceLayer(g *Graph) {
	b.addSignerInstances(g)
	b.addBundleInstances(g)
	b.addLeafInstances(g)
	b.addInstanceEdges(g)
}

func (b *builder) group(g *Graph, id, title string, nodeIDs []string) {
	if len(nodeIDs) == 0 {
		return
	}
	g.Groups = append(g.Groups, &Group{ID: id, Title: title, NodeIDs: nodeIDs})
}

func created(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func (b *builder) addSignerInstances(g *Graph) {
	// Which currently published bundles still carry a given certificate. This
	// is what makes an old signer safe to retire, so it is worth showing on
	// superseded nodes.
	trustedBy := map[string][]string{}
	for _, defName := range sortedKeys(b.bundleDefs) {
		cb := latestBundle(b.bundlesByDef[defName])
		if cb == nil || cb.Spec == nil {
			continue
		}
		for _, tp := range cb.Spec.CertificateThumbprints {
			trustedBy[string(tp)] = append(trustedBy[string(tp)], cb.Name)
		}
	}

	for _, defName := range sortedKeys(b.signerDefs) {
		instances := b.signersByDef[defName]
		if len(instances) == 0 {
			continue
		}
		lag := b.signerLagReasons(defName)
		var ids []string

		for i, obj := range instances {
			ordinal := b.signerOrdinal[obj.Name]
			n := &Node{
				ID:      nodeID("sc", obj.Name),
				Kind:    KindSigningCertificate,
				Name:    obj.Name,
				Ordinal: ordinal,
				Group:   defName,
			}
			if obj.Spec != nil {
				if obj.Spec.Algorithm != "" {
					n.Detail = append(n.Detail, obj.Spec.Algorithm)
				}
				n.Detail = append(n.Detail, "sha256:"+shortDigest(obj.Spec.Thumbprint))
			}
			if ts := created(obj.CreationTimestamp.Time); ts != "" {
				n.Detail = append(n.Detail, ts)
			}

			if i == len(instances)-1 {
				n.Stage = stageFor(ordinal, len(lag) > 0)
				n.Notes = append(n.Notes, lag...)
				if n.Stage == StageOriginal && len(lag) > 0 {
					n.Stalled = true
				}
			} else {
				n.Stage = StageSuperseded
				if names := trustedBy[string(signerThumbprint(obj))]; len(names) > 0 {
					sort.Strings(names)
					n.Detail = append(n.Detail, fmt.Sprintf("still trusted by %d bundle(s)", len(names)))
				} else {
					n.Detail = append(n.Detail, "no longer in any current bundle")
				}
			}
			if obj.Status != nil {
				if problems := problemConditions(obj.Status.Conditions); len(problems) > 0 {
					n.Notes = append(n.Notes, problems...)
					n.Stalled = true
				}
			}

			g.addNode(n)
			ids = append(ids, n.ID)
		}
		b.group(g, nodeID("grp_scd", defName), "SigningCertificateDefinition/"+defName, ids)
	}
}

func (b *builder) addBundleInstances(g *Graph) {
	for _, defName := range sortedKeys(b.bundleDefs) {
		instances := b.bundlesByDef[defName]
		if len(instances) == 0 {
			continue
		}
		lag := b.bundleLagReasons(defName)
		var ids []string

		for i, obj := range instances {
			ordinal := b.bundleOrdinal[obj.Name]
			n := &Node{
				ID:      nodeID("cb", obj.Name),
				Kind:    KindCABundle,
				Name:    obj.Name,
				Ordinal: ordinal,
				Group:   defName,
			}
			if obj.Spec != nil {
				n.Detail = append(n.Detail, fmt.Sprintf("%d certificate(s)", len(obj.Spec.CertificateThumbprints)))
				if obj.Spec.Thumbprint != "" {
					n.Detail = append(n.Detail, "bundle sha256:"+shortDigest(obj.Spec.Thumbprint))
				}
			}
			if ts := created(obj.CreationTimestamp.Time); ts != "" {
				n.Detail = append(n.Detail, ts)
			}

			if i == len(instances)-1 {
				n.Stage = stageFor(ordinal, len(lag) > 0)
				n.Notes = append(n.Notes, lag...)
				if n.Stage == StageOriginal && len(lag) > 0 {
					n.Stalled = true
				}
			} else {
				n.Stage = StageSuperseded
			}
			if obj.Status != nil {
				if problems := problemConditions(obj.Status.Conditions); len(problems) > 0 {
					n.Notes = append(n.Notes, problems...)
					n.Stalled = true
				}
			}

			g.addNode(n)
			ids = append(ids, n.ID)
		}
		b.group(g, nodeID("grp_cbd", defName), "CABundleDefinition/"+defName, ids)
	}
}

func (b *builder) addLeafInstances(g *Graph) {
	for _, defName := range sortedKeys(b.leafDefs) {
		instances := b.leavesByDef[defName]
		if len(instances) == 0 {
			continue
		}
		lag := b.leafLagReasons(defName)
		var ids []string

		for i, obj := range instances {
			ordinal := b.leafOrdinal[obj.Name]
			n := &Node{
				ID:      nodeID("lc", obj.Name),
				Kind:    KindLeafCertificate,
				Name:    obj.Name,
				Ordinal: ordinal,
				Group:   defName,
			}
			if obj.Spec != nil {
				if obj.Spec.Algorithm != "" {
					n.Detail = append(n.Detail, obj.Spec.Algorithm)
				}
				n.Detail = append(n.Detail, "sha256:"+shortDigest(obj.Spec.Thumbprint))
			}
			if ts := created(obj.CreationTimestamp.Time); ts != "" {
				n.Detail = append(n.Detail, ts)
			}

			if i == len(instances)-1 {
				n.Stage = stageFor(ordinal, len(lag) > 0)
				n.Notes = append(n.Notes, lag...)
				if n.Stage == StageOriginal && len(lag) > 0 {
					n.Stalled = true
				}
			} else {
				n.Stage = StageSuperseded
			}
			if obj.Status != nil {
				if problems := problemConditions(obj.Status.Conditions); len(problems) > 0 {
					n.Notes = append(n.Notes, problems...)
					n.Stalled = true
				}
			}

			g.addNode(n)
			ids = append(ids, n.ID)
		}
		b.group(g, nodeID("grp_lcd", defName), "LeafCertificateDefinition/"+defName, ids)
	}
}

func (b *builder) addInstanceEdges(g *Graph) {
	signerByThumbprint := map[string][]*pkiv1.SigningCertificate{}
	for _, defName := range sortedKeys(b.signerDefs) {
		for _, obj := range b.signersByDef[defName] {
			if tp := signerThumbprint(obj); tp != "" {
				signerByThumbprint[string(tp)] = append(signerByThumbprint[string(tp)], obj)
			}
		}
	}
	// resolveSigner maps a thumbprint back to a unique SigningCertificate. If
	// more than one instance carries it, the link is ambiguous and is skipped
	// rather than guessed at.
	resolveSigner := func(tp pkiv1.SHA256Digest) string {
		matches := signerByThumbprint[string(tp)]
		if len(matches) != 1 {
			return ""
		}
		return matches[0].Name
	}

	// Rotation succession within each definition.
	for _, defName := range sortedKeys(b.signerDefs) {
		instances := b.signersByDef[defName]
		for i := 1; i < len(instances); i++ {
			g.addEdge(nodeID("sc", instances[i-1].Name), nodeID("sc", instances[i].Name), "rotated", EdgeSuccession)
		}
	}
	for _, defName := range sortedKeys(b.bundleDefs) {
		instances := b.bundlesByDef[defName]
		for i := 1; i < len(instances); i++ {
			g.addEdge(nodeID("cb", instances[i-1].Name), nodeID("cb", instances[i].Name), "republished", EdgeSuccession)
		}
	}
	for _, defName := range sortedKeys(b.leafDefs) {
		instances := b.leavesByDef[defName]
		for i := 1; i < len(instances); i++ {
			g.addEdge(nodeID("lc", instances[i-1].Name), nodeID("lc", instances[i].Name), "rotated", EdgeSuccession)
		}
	}

	// Intermediate signer issuance.
	for _, defName := range sortedKeys(b.signerDefs) {
		for _, obj := range b.signersByDef[defName] {
			if obj.Status == nil || obj.Status.Issuer == nil {
				continue
			}
			issuerName := ""
			if obj.Status.Issuer.SigningCertificate != nil {
				issuerName = obj.Status.Issuer.SigningCertificate.Name
			}
			if issuerName == "" {
				issuerName = resolveSigner(obj.Status.Issuer.Thumbprint)
			}
			if issuerName == "" {
				continue
			}
			g.addEdge(nodeID("sc", issuerName), nodeID("sc", obj.Name), "issues", EdgeObserved)
		}
	}

	// Bundle membership.
	for _, defName := range sortedKeys(b.bundleDefs) {
		for _, obj := range b.bundlesByDef[defName] {
			target := nodeID("cb", obj.Name)

			// Thumbprints that status.sources attributed to at least one
			// source. status.sources is a per-thumbprint map, not an
			// all-or-nothing one: "when a certificateThumbprints entry is
			// missing from this list, that particular thumbprint does not yet
			// have any identified canonical sources". References carries
			// MinItems=1, so omitting the entry is the only way to express
			// "unattributed", and a partially mapped bundle is normal.
			attributed := map[pkiv1.SHA256Digest]bool{}

			if obj.Status != nil {
				for _, entry := range obj.Status.Sources {
					for _, ref := range entry.References {
						switch ref.Type {
						case pkiv1.CABundleSourceTypeSigningCertificate:
							if ref.SigningCertificate == nil {
								continue
							}
							g.addEdge(nodeID("sc", ref.SigningCertificate.Name), target, "in bundle", EdgeObserved)
							attributed[entry.Thumbprint] = true
						case pkiv1.CABundleSourceTypeCABundle:
							if ref.CABundle == nil {
								continue
							}
							g.addEdge(nodeID("cb", ref.CABundle.Name), target, "aggregated", EdgeObserved)
							attributed[entry.Thumbprint] = true
						case pkiv1.CABundleSourceTypeConfigMap:
							if ref.ConfigMap == nil {
								continue
							}
							name := ref.ConfigMap.Namespace + "/" + ref.ConfigMap.Name
							cm := g.addNode(&Node{
								ID:      nodeID("cm", name),
								Kind:    KindConfigMap,
								Name:    name,
								Ordinal: -1,
								Stage:   StageUnobserved,
								Detail:  []string{"user-supplied CA"},
								Notes:   []string{"contents are not observable through pki.openshift.io/v1"},
							})
							g.addEdge(cm.ID, target, "contributes", EdgeDeclared)
							attributed[entry.Thumbprint] = true
						}
					}
				}
			}

			// Fall back per thumbprint, not per bundle. A bundle that has
			// some attributed members and some unattributed ones must still
			// get an edge for every member it carries: a missing edge reads
			// as "that certificate is not in the bundle", which is a lie the
			// diagram gives no hint of.
			if obj.Spec == nil {
				continue
			}
			for _, tp := range obj.Spec.CertificateThumbprints {
				if attributed[tp] {
					continue
				}
				if name := resolveSigner(tp); name != "" {
					g.addEdge(nodeID("sc", name), target, "in bundle", EdgeObserved)
					continue
				}
				// Nothing accounts for this certificate: status.sources has
				// no entry and no observed SigningCertificate uniquely
				// matches it. Draw it anyway. Silently omitting it would
				// make the bundle look smaller than it is, and "this cert is
				// trusted and we cannot say why" is exactly what an operator
				// debugging a trust problem needs to see.
				//
				// Not marked Stalled: an unattributed thumbprint can equally
				// mean the ca-bundle-controller has not caught up yet, and
				// the observation API gives us no way to tell the two apart.
				// The note says what is known instead of guessing.
				cert := g.addNode(&Node{
					ID:      nodeID("uc", string(tp)),
					Kind:    KindUnattributedCertificate,
					Name:    "sha256:" + shortDigest(tp),
					Ordinal: -1,
					Stage:   StageUnobserved,
					Notes:   []string{"in the bundle, but no declared source accounts for it"},
				})
				g.addEdge(cert.ID, target, "contributes", EdgeDeclared)
			}
		}
	}

	// Leaf issuance.
	for _, defName := range sortedKeys(b.leafDefs) {
		for _, obj := range b.leavesByDef[defName] {
			if obj.Status == nil || obj.Status.Issuer == nil {
				continue
			}
			issuerName := ""
			if obj.Status.Issuer.SigningCertificate != nil {
				issuerName = obj.Status.Issuer.SigningCertificate.Name
			}
			if issuerName == "" {
				issuerName = resolveSigner(obj.Status.Issuer.Thumbprint)
			}
			if issuerName == "" {
				continue
			}
			g.addEdge(nodeID("sc", issuerName), nodeID("lc", obj.Name), "issues", EdgeObserved)
		}
	}
}

// linkDefinitionsToCurrent joins the two layers in the combined view.
func (b *builder) linkDefinitionsToCurrent(g *Graph) {
	for _, defName := range sortedKeys(b.signerDefs) {
		if latest := latestSigner(b.signersByDef[defName]); latest != nil {
			g.addEdge(nodeID("scd", defName), nodeID("sc", latest.Name), "current", EdgeCurrent)
		}
	}
	for _, defName := range sortedKeys(b.bundleDefs) {
		if latest := latestBundle(b.bundlesByDef[defName]); latest != nil {
			g.addEdge(nodeID("cbd", defName), nodeID("cb", latest.Name), "current", EdgeCurrent)
		}
	}
	for _, defName := range sortedKeys(b.leafDefs) {
		if latest := latestLeaf(b.leavesByDef[defName]); latest != nil {
			g.addEdge(nodeID("lcd", defName), nodeID("lc", latest.Name), "current", EdgeCurrent)
		}
	}
}
