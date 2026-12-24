package rendercertchain

import (
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkiv1 "github.com/openshift/api/pki/v1"
)

// partiallyAttributedSnapshot models the case the producer documents and its
// own fixtures exercise: a CABundle carrying three certificates where
// status.sources can only account for one of them.
//
// The ca-bundle-controller omits a thumbprint it cannot attribute rather than
// recording it with an empty reference list -- References carries MinItems=1,
// so omission is the only way to say "unattributed". Per the API: "when a
// certificateThumbprints entry is missing from this list, that particular
// thumbprint does not yet have any identified canonical sources."
//
// This happens whenever a declared source ConfigMap is absent or unparseable,
// which is exactly the cluster an operator is likely to be debugging.
func partiallyAttributedSnapshot() *Snapshot {
	signer := func(name string, tp pkiv1.SHA256Digest) pkiv1.SigningCertificate {
		return pkiv1.SigningCertificate{
			ObjectMeta: metav1.ObjectMeta{Name: name, CreationTimestamp: ts(1, 2)},
			Spec: &pkiv1.SigningCertificateSpec{
				SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "signer-" + name},
				Thumbprint:                   tp,
			},
		}
	}

	return &Snapshot{
		SigningCertificateDefinitions: []pkiv1.SigningCertificateDefinition{
			{ObjectMeta: metav1.ObjectMeta{Name: "signer-a-0"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "signer-b-0"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "signer-c-0"}},
		},
		SigningCertificates: []pkiv1.SigningCertificate{
			signer("a-0", digestA),
			signer("b-0", digestB),
			signer("c-0", digestC),
		},
		CABundleDefinitions: []pkiv1.CABundleDefinition{
			{ObjectMeta: metav1.ObjectMeta{Name: "trust"}},
		},
		CABundles: []pkiv1.CABundle{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "trust-0", CreationTimestamp: ts(1, 3)},
				Spec: &pkiv1.CABundleSpec{
					CABundleDefinition: &pkiv1.CABundleDefinitionReference{Name: "trust"},
					// digestD is carried by no SigningCertificate and has no
					// status.sources entry: nothing in the observation API
					// can explain why it is trusted.
					CertificateThumbprints: []pkiv1.SHA256Digest{digestA, digestB, digestC, digestD},
					Thumbprint:             digestE,
				},
				// Only digestA is attributed. digestB and digestC are absent
				// from status.sources entirely.
				Status: &pkiv1.CABundleStatus{
					Sources: []pkiv1.CABundleCertificateThumbprint{{
						Thumbprint: digestA,
						References: []pkiv1.CABundleCertificateSource{{
							Type:               pkiv1.CABundleSourceTypeSigningCertificate,
							SigningCertificate: &pkiv1.SigningCertificateReference{Name: "a-0"},
						}},
					}},
				},
			},
		},
	}
}

// TestBundleMembershipPartialSources is a regression test: a bundle-wide
// "resolved" flag made one attributed thumbprint suppress the thumbprint-match
// fallback for every other member, so unattributed certificates were dropped
// from the diagram with no warning. A missing edge reads as "that certificate
// is not in the bundle", which is worse than a crash because it looks correct.
func TestBundleMembershipPartialSources(t *testing.T) {
	g := BuildGraph(partiallyAttributedSnapshot(), ViewHistory)

	target := nodeID("cb", "trust-0")
	var got []string
	for _, e := range g.Edges {
		if e.To == target && e.Label == "in bundle" {
			got = append(got, e.From)
		}
	}

	// All three members must be drawn: digestA via status.sources, digestB
	// and digestC via the per-thumbprint fallback.
	want := []string{
		nodeID("sc", "a-0"),
		nodeID("sc", "b-0"),
		nodeID("sc", "c-0"),
	}
	if diff := cmp.Diff(want, got, cmpopts.SortSlices(func(a, b string) bool { return a < b })); diff != "" {
		t.Errorf("unexpected bundle membership edges (-want +got):\n%s", diff)
	}
}

// TestBundleMembershipUnattributed covers the certificate nothing can
// explain: absent from status.sources and matching no observed
// SigningCertificate. It must still appear, because omitting it understates
// what the cluster trusts, and "trusted, origin unknown" is a finding in its
// own right.
func TestBundleMembershipUnattributed(t *testing.T) {
	g := BuildGraph(partiallyAttributedSnapshot(), ViewHistory)

	id := nodeID("uc", string(digestD))
	node := g.byID[id]
	if node == nil {
		t.Fatalf("expected an unattributed-certificate node for digestD, got nodes: %v", nodeIDs(g))
	}
	if node.Kind != KindUnattributedCertificate {
		t.Errorf("Kind = %q, want %q", node.Kind, KindUnattributedCertificate)
	}
	if node.Stage != StageUnobserved {
		t.Errorf("Stage = %q, want %q (grey)", node.Stage, StageUnobserved)
	}
	// Deliberately not Stalled: an unattributed thumbprint can equally mean
	// the controller has not caught up, and we cannot tell the cases apart.
	if node.Stalled {
		t.Error("unattributed certificate should not be flagged as needing attention")
	}
	if len(node.Notes) == 0 {
		t.Error("expected a note explaining why the certificate is unattributed")
	}

	var found bool
	for _, e := range g.Edges {
		if e.From == id && e.To == nodeID("cb", "trust-0") {
			found = true
		}
	}
	if !found {
		t.Error("expected an edge from the unattributed certificate into the bundle")
	}
}

func nodeIDs(g *Graph) []string {
	out := make([]string, 0, len(g.Nodes))
	for _, n := range g.Nodes {
		out = append(out, n.ID)
	}
	return out
}

// TestBundleMembershipNoDuplicateEdges guards the other direction: a
// thumbprint already attributed through status.sources must not also pick up a
// fallback edge.
func TestBundleMembershipNoDuplicateEdges(t *testing.T) {
	g := BuildGraph(partiallyAttributedSnapshot(), ViewHistory)

	seen := map[string]int{}
	for _, e := range g.Edges {
		seen[e.From+"->"+e.To+"|"+e.Label]++
	}
	for key, n := range seen {
		if n > 1 {
			t.Errorf("edge %s emitted %d times, want 1", key, n)
		}
	}
}
