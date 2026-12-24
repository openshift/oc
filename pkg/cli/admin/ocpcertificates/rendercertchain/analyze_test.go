package rendercertchain

import (
	"testing"

	"github.com/google/go-cmp/cmp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkiv1 "github.com/openshift/api/pki/v1"
)

func TestParseOrdinal(t *testing.T) {
	tests := []struct {
		name       string
		definition string
		object     string
		want       int64
		wantOK     bool
	}{
		{name: "first ordinal", definition: "signer", object: "signer-0", want: 0, wantOK: true},
		{name: "later ordinal", definition: "signer", object: "signer-12", want: 12, wantOK: true},
		{name: "definition name contains dashes", definition: "a-b-c", object: "a-b-c-3", want: 3, wantOK: true},
		{name: "leading zero rejected", definition: "signer", object: "signer-01", wantOK: false},
		{name: "explicit sign rejected", definition: "signer", object: "signer-+1", wantOK: false},
		{name: "negative rejected", definition: "signer", object: "signer--1", wantOK: false},
		{name: "non numeric rejected", definition: "signer", object: "signer-x", wantOK: false},
		{name: "missing suffix rejected", definition: "signer", object: "signer", wantOK: false},
		{name: "empty suffix rejected", definition: "signer", object: "signer-", wantOK: false},
		{name: "wrong definition rejected", definition: "signer", object: "other-0", wantOK: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := parseOrdinal(tc.definition, tc.object)
			if ok != tc.wantOK {
				t.Fatalf("parseOrdinal(%q, %q) ok = %v, want %v", tc.definition, tc.object, ok, tc.wantOK)
			}
			if ok && got != tc.want {
				t.Errorf("parseOrdinal(%q, %q) = %d, want %d", tc.definition, tc.object, got, tc.want)
			}
		})
	}
}

func TestStageFor(t *testing.T) {
	tests := []struct {
		name    string
		ordinal int64
		lagging bool
		want    Stage
	}{
		{name: "first material is original", ordinal: 0, want: StageOriginal},
		{name: "first material stays original while lagging", ordinal: 0, lagging: true, want: StageOriginal},
		{name: "rotated and lagging is in progress", ordinal: 1, lagging: true, want: StageInProgress},
		{name: "rotated and caught up is completed", ordinal: 3, want: StageCompleted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := stageFor(tc.ordinal, tc.lagging); got != tc.want {
				t.Errorf("stageFor(%d, %v) = %q, want %q", tc.ordinal, tc.lagging, got, tc.want)
			}
		})
	}
}

func TestSkippedOrdinalNote(t *testing.T) {
	tests := []struct {
		name   string
		next   int64
		latest int64
		want   string
	}{
		{name: "steady state", next: 3, latest: 2},
		{name: "status not yet bumped", next: 2, latest: 2},
		{name: "no instances", next: 4, latest: -1},
		{name: "one skipped", next: 4, latest: 2, want: "ordinal 3 was allocated but no CABundle was observed for it"},
		{name: "several skipped", next: 6, latest: 2, want: "ordinals 3-5 were allocated but no CABundle was observed for them"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := skippedOrdinalNote("CABundle", tc.next, tc.latest); got != tc.want {
				t.Errorf("skippedOrdinalNote(%d, %d) = %q, want %q", tc.next, tc.latest, got, tc.want)
			}
		})
	}
}

func TestProblemConditions(t *testing.T) {
	got := problemConditions([]metav1.Condition{
		{Type: "Ready", Status: metav1.ConditionTrue},
		{Type: "Ready", Status: metav1.ConditionFalse, Reason: "SecretMissing"},
		{Type: "Degraded", Status: metav1.ConditionFalse},
		{Type: "Degraded", Status: metav1.ConditionTrue, Reason: "SignerExpired"},
		{Type: "Verified", Status: metav1.ConditionUnknown},
	})
	want := []string{
		"Ready=False: SecretMissing",
		"Degraded=True: SignerExpired",
		"Verified=Unknown",
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("unexpected conditions (-want +got):\n%s", diff)
	}
}

// TestBuildGraphStages pins the stage derivation for the fixture cluster: a
// root signer that has rotated but whose leaf has not been re-issued.
func TestBuildGraphStages(t *testing.T) {
	g := BuildGraph(rotationInProgressSnapshot(), ViewCombined)

	type observed struct {
		Stage   Stage
		Stalled bool
	}
	got := map[string]observed{}
	for _, n := range g.Nodes {
		got[string(n.Kind)+"/"+n.Name] = observed{Stage: n.Stage, Stalled: n.Stalled}
	}

	want := map[string]observed{
		// The root signer rotated to -1 but the leaf still carries -0, so the
		// rotation is in flight.
		"SigningCertificateDefinition/kube-control-plane-signer": {Stage: StageInProgress},
		"SigningCertificate/kube-control-plane-signer-0":         {Stage: StageSuperseded},
		"SigningCertificate/kube-control-plane-signer-1":         {Stage: StageInProgress},

		// This signer has never rotated and nothing downstream is waiting.
		"SigningCertificateDefinition/aggregator-front-proxy-signer": {Stage: StageOriginal},
		"SigningCertificate/aggregator-front-proxy-signer-0":         {Stage: StageOriginal},

		// The bundle absorbed both signer certificates, so its own rotation is
		// complete.
		"CABundleDefinition/kube-apiserver-client-ca": {Stage: StageCompleted},
		"CABundle/kube-apiserver-client-ca-0":         {Stage: StageSuperseded},
		"CABundle/kube-apiserver-client-ca-1":         {Stage: StageCompleted},

		// The leaf has never rotated, so it stays black, but it is stalled
		// behind a signer that has.
		"LeafCertificateDefinition/kube-apiserver-to-kubelet-client": {Stage: StageOriginal, Stalled: true},
		"LeafCertificate/kube-apiserver-to-kubelet-client-0":         {Stage: StageOriginal, Stalled: true},

		// Raw user CA material is referenced but its contents are not
		// observable through pki.openshift.io/v1.
		"ConfigMap/openshift-config/user-ca-bundle": {Stage: StageUnobserved},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("unexpected stages (-want +got):\n%s", diff)
	}

	if len(g.Warnings) != 0 {
		t.Errorf("expected no warnings, got %v", g.Warnings)
	}
}

func TestBuildGraphChainEdges(t *testing.T) {
	g := BuildGraph(rotationInProgressSnapshot(), ViewChain)

	var got []Edge
	for _, e := range g.Edges {
		got = append(got, *e)
	}

	want := []Edge{
		{
			From:  nodeID("scd", "kube-control-plane-signer"),
			To:    nodeID("cbd", "kube-apiserver-client-ca"),
			Label: "trusts",
			Style: EdgeObserved,
		},
		{
			From:  nodeID("scd", "aggregator-front-proxy-signer"),
			To:    nodeID("cbd", "kube-apiserver-client-ca"),
			Label: "trusts",
			Style: EdgeObserved,
		},
		{
			From:  nodeID("cm", "openshift-config/user-ca-bundle"),
			To:    nodeID("cbd", "kube-apiserver-client-ca"),
			Label: "contributes",
			Style: EdgeDeclared,
		},
		{
			// Declared, not observed: the leaf is still issued by the
			// superseded certificate of this signer.
			From:  nodeID("scd", "kube-control-plane-signer"),
			To:    nodeID("lcd", "kube-apiserver-to-kubelet-client"),
			Label: "issues",
			Style: EdgeDeclared,
		},
	}

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("unexpected chain edges (-want +got):\n%s", diff)
	}
}

// TestBuildGraphUnknownReference proves a dangling reference is reported
// rather than silently dropped.
func TestBuildGraphUnknownReference(t *testing.T) {
	snapshot := &Snapshot{
		CABundleDefinitions: []pkiv1.CABundleDefinition{{
			ObjectMeta: metav1.ObjectMeta{Name: "bundle"},
			Spec: &pkiv1.CABundleDefinitionSpec{
				ConfigMap: &pkiv1.ConfigMapReference{Namespace: "ns", Name: "cm"},
				Sources: []pkiv1.CABundleDefinitionSource{{
					Type:                         pkiv1.CABundleDefinitionSourceTypeSigningCertificateDefinition,
					SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "missing"},
				}},
			},
		}},
	}

	g := BuildGraph(snapshot, ViewChain)
	want := []string{`CABundleDefinition/bundle sources unknown SigningCertificateDefinition "missing"`}
	if diff := cmp.Diff(want, g.Warnings); diff != "" {
		t.Errorf("unexpected warnings (-want +got):\n%s", diff)
	}
}

// TestBuildGraphSkippedOrdinal proves an allocated-but-absent ordinal is
// surfaced as a stall rather than ignored.
func TestBuildGraphSkippedOrdinal(t *testing.T) {
	snapshot := &Snapshot{
		SigningCertificateDefinitions: []pkiv1.SigningCertificateDefinition{{
			ObjectMeta: metav1.ObjectMeta{Name: "signer"},
			Spec: &pkiv1.SigningCertificateDefinitionSpec{
				Secret: &pkiv1.SecretReference{Namespace: "ns", Name: "signer"},
			},
			Status: &pkiv1.SigningCertificateDefinitionStatus{NextSigningCertificateOrdinal: 4},
		}},
		SigningCertificates: []pkiv1.SigningCertificate{{
			ObjectMeta: metav1.ObjectMeta{Name: "signer-1"},
			Spec: &pkiv1.SigningCertificateSpec{
				SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "signer"},
				Thumbprint:                   digestA,
			},
		}},
	}

	g := BuildGraph(snapshot, ViewChain)
	n := g.byID[nodeID("scd", "signer")]
	if n == nil {
		t.Fatal("expected a node for the signer definition")
	}
	if !n.Stalled {
		t.Error("expected the definition to be marked stalled")
	}
	want := []string{"ordinals 2-3 were allocated but no SigningCertificate was observed for them"}
	if diff := cmp.Diff(want, n.Notes); diff != "" {
		t.Errorf("unexpected notes (-want +got):\n%s", diff)
	}
}

func TestNodeIDDisambiguates(t *testing.T) {
	a := nodeID("scd", "a-b")
	b := nodeID("scd", "a.b")
	if a == b {
		t.Errorf("names %q and %q produced the same node id %q", "a-b", "a.b", a)
	}
	if got := nodeID("scd", "plain0"); got != "scd_plain0" {
		t.Errorf("nodeID for an already safe name = %q, want %q", got, "scd_plain0")
	}
}
