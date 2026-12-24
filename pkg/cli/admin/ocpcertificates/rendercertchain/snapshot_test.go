package rendercertchain

import (
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	pkiv1 "github.com/openshift/api/pki/v1"
)

// Fixture thumbprints. Real digests are SHA-256 over DER; these only need to
// be 64 lowercase hex characters and distinct from each other.
const (
	digestA pkiv1.SHA256Digest = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	digestB pkiv1.SHA256Digest = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	digestC pkiv1.SHA256Digest = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	digestD pkiv1.SHA256Digest = "dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
	digestE pkiv1.SHA256Digest = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	digestF pkiv1.SHA256Digest = "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff"
)

func ts(month, day int) metav1.Time {
	return metav1.NewTime(time.Date(2026, time.Month(month), day, 3, 4, 5, 0, time.UTC))
}

// rotationInProgressSnapshot is the typed equivalent of
// testdata/rotation-in-progress. It models a root signer that has rotated once,
// a CA bundle that has absorbed both of its certificates, a second signer that
// has never rotated, and a leaf that is still issued by the superseded signer.
func rotationInProgressSnapshot() *Snapshot {
	return &Snapshot{
		SigningCertificateDefinitions: []pkiv1.SigningCertificateDefinition{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-control-plane-signer"},
				Spec: &pkiv1.SigningCertificateDefinitionSpec{
					Secret: &pkiv1.SecretReference{Namespace: "openshift-kube-apiserver-operator", Name: "kube-control-plane-signer"},
				},
				Status: &pkiv1.SigningCertificateDefinitionStatus{NextSigningCertificateOrdinal: 2},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "aggregator-front-proxy-signer"},
				Spec: &pkiv1.SigningCertificateDefinitionSpec{
					Secret: &pkiv1.SecretReference{Namespace: "openshift-kube-apiserver-operator", Name: "aggregator-client-signer"},
				},
				Status: &pkiv1.SigningCertificateDefinitionStatus{NextSigningCertificateOrdinal: 1},
			},
		},
		SigningCertificates: []pkiv1.SigningCertificate{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-control-plane-signer-0", CreationTimestamp: ts(1, 2)},
				Spec: &pkiv1.SigningCertificateSpec{
					SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "kube-control-plane-signer"},
					Algorithm:                    "RSA-2048",
					Thumbprint:                   digestA,
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-control-plane-signer-1", CreationTimestamp: ts(6, 2)},
				Spec: &pkiv1.SigningCertificateSpec{
					SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "kube-control-plane-signer"},
					Algorithm:                    "ECDSA-P256",
					Thumbprint:                   digestB,
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "aggregator-front-proxy-signer-0", CreationTimestamp: ts(1, 2)},
				Spec: &pkiv1.SigningCertificateSpec{
					SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "aggregator-front-proxy-signer"},
					Algorithm:                    "RSA-2048",
					Thumbprint:                   digestC,
				},
			},
		},
		CABundleDefinitions: []pkiv1.CABundleDefinition{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-client-ca"},
				Spec: &pkiv1.CABundleDefinitionSpec{
					ConfigMap: &pkiv1.ConfigMapReference{Namespace: "openshift-kube-apiserver", Name: "client-ca"},
					Sources: []pkiv1.CABundleDefinitionSource{
						{
							Type:                         pkiv1.CABundleDefinitionSourceTypeSigningCertificateDefinition,
							SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "kube-control-plane-signer"},
						},
						{
							Type:                         pkiv1.CABundleDefinitionSourceTypeSigningCertificateDefinition,
							SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "aggregator-front-proxy-signer"},
						},
						{
							Type:      pkiv1.CABundleDefinitionSourceTypeConfigMap,
							ConfigMap: &pkiv1.ConfigMapReference{Namespace: "openshift-config", Name: "user-ca-bundle"},
						},
					},
				},
				Status: &pkiv1.CABundleDefinitionStatus{NextCABundleOrdinal: 2},
			},
		},
		CABundles: []pkiv1.CABundle{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-client-ca-0", CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 6, 0, time.UTC))},
				Spec: &pkiv1.CABundleSpec{
					CABundleDefinition:     &pkiv1.CABundleDefinitionReference{Name: "kube-apiserver-client-ca"},
					CertificateThumbprints: []pkiv1.SHA256Digest{digestA, digestC},
					Thumbprint:             digestE,
				},
				Status: &pkiv1.CABundleStatus{
					Sources: []pkiv1.CABundleCertificateThumbprint{
						{
							Thumbprint: digestA,
							References: []pkiv1.CABundleCertificateSource{{
								Type:               pkiv1.CABundleSourceTypeSigningCertificate,
								SigningCertificate: &pkiv1.SigningCertificateReference{Name: "kube-control-plane-signer-0"},
							}},
						},
						{
							Thumbprint: digestC,
							References: []pkiv1.CABundleCertificateSource{{
								Type:               pkiv1.CABundleSourceTypeSigningCertificate,
								SigningCertificate: &pkiv1.SigningCertificateReference{Name: "aggregator-front-proxy-signer-0"},
							}},
						},
					},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-client-ca-1", CreationTimestamp: metav1.NewTime(time.Date(2026, 6, 2, 3, 4, 6, 0, time.UTC))},
				Spec: &pkiv1.CABundleSpec{
					CABundleDefinition:     &pkiv1.CABundleDefinitionReference{Name: "kube-apiserver-client-ca"},
					CertificateThumbprints: []pkiv1.SHA256Digest{digestA, digestB, digestC},
					Thumbprint:             digestF,
				},
				Status: &pkiv1.CABundleStatus{
					Sources: []pkiv1.CABundleCertificateThumbprint{
						{
							Thumbprint: digestA,
							References: []pkiv1.CABundleCertificateSource{{
								Type:               pkiv1.CABundleSourceTypeSigningCertificate,
								SigningCertificate: &pkiv1.SigningCertificateReference{Name: "kube-control-plane-signer-0"},
							}},
						},
						{
							Thumbprint: digestB,
							References: []pkiv1.CABundleCertificateSource{{
								Type:               pkiv1.CABundleSourceTypeSigningCertificate,
								SigningCertificate: &pkiv1.SigningCertificateReference{Name: "kube-control-plane-signer-1"},
							}},
						},
						{
							Thumbprint: digestC,
							References: []pkiv1.CABundleCertificateSource{{
								Type:               pkiv1.CABundleSourceTypeSigningCertificate,
								SigningCertificate: &pkiv1.SigningCertificateReference{Name: "aggregator-front-proxy-signer-0"},
							}},
						},
					},
				},
			},
		},
		LeafCertificateDefinitions: []pkiv1.LeafCertificateDefinition{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-to-kubelet-client"},
				Spec: &pkiv1.LeafCertificateDefinitionSpec{
					SigningCertificateDefinition: &pkiv1.SigningCertificateDefinitionReference{Name: "kube-control-plane-signer"},
					Secret:                       &pkiv1.SecretReference{Namespace: "openshift-kube-apiserver", Name: "kubelet-client"},
				},
				Status: &pkiv1.LeafCertificateDefinitionStatus{NextLeafCertificateOrdinal: 1},
			},
		},
		LeafCertificates: []pkiv1.LeafCertificate{
			{
				ObjectMeta: metav1.ObjectMeta{Name: "kube-apiserver-to-kubelet-client-0", CreationTimestamp: metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 7, 0, time.UTC))},
				Spec: &pkiv1.LeafCertificateSpec{
					LeafCertificateDefinition: &pkiv1.LeafCertificateDefinitionReference{Name: "kube-apiserver-to-kubelet-client"},
					Algorithm:                 "RSA-2048",
					Thumbprint:                digestD,
				},
				Status: &pkiv1.LeafCertificateStatus{
					Issuer: &pkiv1.IssuerThumbprint{
						Thumbprint:         digestA,
						SigningCertificate: &pkiv1.SigningCertificateReference{Name: "kube-control-plane-signer-0"},
					},
				},
			},
		},
	}
}

func TestLoadFromPath(t *testing.T) {
	got, err := LoadFromPath("testdata/rotation-in-progress")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	want := rotationInProgressSnapshot()

	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("unexpected snapshot (-want +got):\n%s", diff)
	}
}

func TestLoadFromPathSingleFile(t *testing.T) {
	got, err := LoadFromPath("testdata/rotation-in-progress/leaves.yaml")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got.LeafCertificateDefinitions) != 1 || len(got.LeafCertificates) != 1 {
		t.Fatalf("expected one leaf definition and one leaf certificate, got %d and %d",
			len(got.LeafCertificateDefinitions), len(got.LeafCertificates))
	}
	if got.IsEmpty() {
		t.Errorf("snapshot should not be empty")
	}
}

func TestLoadFromPathIgnoresForeignObjects(t *testing.T) {
	got, err := LoadFromPath("testdata/rotation-in-progress/unrelated.yaml")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !got.IsEmpty() {
		t.Errorf("expected a core v1 ConfigMap to be ignored, got %+v", got)
	}
}

func TestLoadFromPathMissing(t *testing.T) {
	if _, err := LoadFromPath("testdata/does-not-exist"); err == nil {
		t.Fatal("expected an error for a missing path")
	}
}
