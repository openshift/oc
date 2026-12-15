package release

import (
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	imageapi "github.com/openshift/api/image/v1"
	imagereference "github.com/openshift/library-go/pkg/image/reference"
)

const testDigestA = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const testDigestB = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

func TestRewriteReleaseImageFlatMirror(t *testing.T) {
	src, err := imagereference.Parse("quay.io/openshift-release-dev/ocp-v4.0-art-dev@" + testDigestA)
	if err != nil {
		t.Fatal(err)
	}
	got, err := rewriteReleaseImage(src, "registry.example.com/ocp4/openshift4", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := "registry.example.com/ocp4/openshift4@" + testDigestA
	if got.Exact() != want {
		t.Fatalf("got %s, want %s", got.Exact(), want)
	}
}

func TestRewriteReleaseImageMappingWins(t *testing.T) {
	src, err := imagereference.Parse("quay.io/openshift-release-dev/ocp-v4.0-art-dev@" + testDigestA)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []repositoryMapping{{
		Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev",
		Dest:   "registry.example.com/openshift/art",
	}}
	got, err := rewriteReleaseImage(src, "registry.example.com/ocp4/openshift4", mappings)
	if err != nil {
		t.Fatal(err)
	}
	want := "registry.example.com/openshift/art@" + testDigestA
	if got.Exact() != want {
		t.Fatalf("got %s, want %s", got.Exact(), want)
	}
}

func TestRewriteReleaseImageLongestMapping(t *testing.T) {
	src, err := imagereference.Parse("quay.io/openshift-release-dev/ocp-v4.0-art-dev@" + testDigestA)
	if err != nil {
		t.Fatal(err)
	}
	mappings := []repositoryMapping{
		{Source: "quay.io/openshift-release-dev", Dest: "registry.example.com/short"},
		{Source: "quay.io/openshift-release-dev/ocp-v4.0-art-dev", Dest: "registry.example.com/long"},
	}
	got, err := rewriteReleaseImage(src, "", mappings)
	if err != nil {
		t.Fatal(err)
	}
	if got.Exact() != "registry.example.com/long@"+testDigestA {
		t.Fatalf("got %s", got.Exact())
	}
}

func TestRewriteReleaseImageRejectsTag(t *testing.T) {
	src, err := imagereference.Parse("quay.io/example/cli:latest")
	if err != nil {
		t.Fatal(err)
	}
	_, err = rewriteReleaseImage(src, "registry.example.com/ocp4/openshift4", nil)
	if err == nil {
		t.Fatal("expected an error for a tag pull spec")
	}
}

func TestPlanVerifyProbesDedupesDigest(t *testing.T) {
	is := &imageapi.ImageStream{
		Spec: imageapi.ImageStreamSpec{
			Tags: []imageapi.TagReference{
				dockerTag("cluster-version-operator", "quay.io/openshift-release-dev/ocp-v4.0-art-dev@"+testDigestA),
				dockerTag("same-bits", "quay.io/openshift-release-dev/ocp-v4.0-art-dev@"+testDigestA),
				dockerTag("cluster-kube-apiserver-operator", "quay.io/openshift-release-dev/ocp-v4.0-art-dev@"+testDigestB),
			},
		},
	}
	probes, err := planVerifyProbes(is, "registry.example.com/ocp4/openshift4", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(probes) != 2 {
		t.Fatalf("got %d probes, want 2", len(probes))
	}
	if probes[0].label != "cluster-version-operator, same-bits" {
		t.Fatalf("label %q", probes[0].label)
	}
	if !probes[0].rewritten {
		t.Fatal("expected the flat mirror to rewrite the pull spec")
	}
}

func TestParseRepositoryMappings(t *testing.T) {
	mappings, err := parseRepositoryMappings(strings.NewReader("# comment\n\nquay.io/a=registry.example.com/a/\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(mappings) != 1 || mappings[0].Dest != "registry.example.com/a" {
		t.Fatalf("%+v", mappings)
	}
}

func TestVerifySummary(t *testing.T) {
	got := verifySummary(142, 0, "registry.example.com/ocp4/openshift4")
	want := "All 142 release images are present in registry.example.com/ocp4/openshift4."
	if got != want {
		t.Fatalf("got %q", got)
	}
	if got := verifySummary(1, 1, ""); got != "1 present, 1 missing." {
		t.Fatalf("got %q", got)
	}
}

func TestFormatVerifyResults(t *testing.T) {
	missing, lines := formatVerifyResults([]verifyResult{
		{verifyProbe: verifyProbe{label: "b", digest: testDigestB}},
		{verifyProbe: verifyProbe{label: "a", digest: testDigestA}, err: errString("manifest unknown")},
	}, "registry.example.com/ocp4/openshift4")
	if missing != 1 {
		t.Fatalf("missing %d", missing)
	}
	if lines[0] != "FAIL  a  "+testDigestA+"  manifest unknown" {
		t.Fatalf("line 0 %q", lines[0])
	}
	if lines[1] != "PASS  b  "+testDigestB {
		t.Fatalf("line 1 %q", lines[1])
	}
	if lines[2] != "1 present, 1 missing." {
		t.Fatalf("summary %q", lines[2])
	}
}

func dockerTag(name, pullspec string) imageapi.TagReference {
	return imageapi.TagReference{
		Name: name,
		From: &corev1.ObjectReference{Kind: "DockerImage", Name: pullspec},
	}
}

type errString string

func (e errString) Error() string { return string(e) }
