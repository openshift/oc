package release

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	imageapi "github.com/openshift/api/image/v1"
	imagereference "github.com/openshift/library-go/pkg/image/reference"
	"github.com/openshift/library-go/pkg/image/registryclient"
	"github.com/openshift/oc/pkg/cli/image/strategy"
)

const testDigestA = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const testDigestB = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"

func TestRewriteReleaseImageFlatMirror(t *testing.T) {
	src, err := imagereference.Parse("quay.io/openshift-release-dev/ocp-v4.0-art-dev@" + testDigestA)
	if err != nil {
		t.Fatal(err)
	}
	got, located, err := rewriteReleaseImage(src, "registry.example.com/ocp4/openshift4", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !located {
		t.Fatal("expected --to to locate the image")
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
	got, located, err := rewriteReleaseImage(src, "registry.example.com/ocp4/openshift4", mappings)
	if err != nil {
		t.Fatal(err)
	}
	if !located {
		t.Fatal("expected the mapping to locate the image")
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
	got, located, err := rewriteReleaseImage(src, "", mappings)
	if err != nil {
		t.Fatal(err)
	}
	if !located {
		t.Fatal("expected the longest mapping to locate the image")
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
	_, _, err = rewriteReleaseImage(src, "registry.example.com/ocp4/openshift4", nil)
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
	if !probes[0].located {
		t.Fatal("expected the flat mirror to name the repository")
	}
}

func TestPlanVerifyProbesKeepsMappingEligibility(t *testing.T) {
	mappings := []repositoryMapping{{
		Source: "quay.io/a",
		Dest:   "mirror.example.com/a",
	}}
	orders := [][]string{
		{"mirror.example.com/a@" + testDigestA, "quay.io/a/image@" + testDigestA},
		{"quay.io/a/image@" + testDigestA, "mirror.example.com/a@" + testDigestA},
	}
	for _, order := range orders {
		is := &imageapi.ImageStream{Spec: imageapi.ImageStreamSpec{Tags: []imageapi.TagReference{
			dockerTag("first", order[0]),
			dockerTag("second", order[1]),
		}}}
		probes, err := planVerifyProbes(is, "", mappings)
		if err != nil {
			t.Fatal(err)
		}
		if len(probes) != 2 {
			t.Fatalf("order %v: got %d probes", order, len(probes))
		}
		pending, failed := applyUnmappedMappingFailures(probes, true)
		if len(pending) != 1 || len(failed) != 1 {
			t.Fatalf("order %v: pending %d failed %d", order, len(pending), len(failed))
		}
		if !pending[0].located {
			t.Fatalf("order %v: mapped probe %+v", order, pending[0])
		}
		if pending[0].ref.Ref.Exact() != "mirror.example.com/a@"+testDigestA {
			t.Fatalf("order %v: dest %s", order, pending[0].ref.Ref.Exact())
		}
		if failed[0].located {
			t.Fatalf("order %v: unmapped probe %+v", order, failed[0])
		}
		if failed[0].err.Error() != "no mapping for repository mirror.example.com/a" {
			t.Fatalf("order %v: %v", order, failed[0].err)
		}
		// A mirror file may resolve the repository the mapping did not name.
		pending, failed = applyUnmappedMappingFailures(probes, false)
		if len(pending) != 2 || len(failed) != 0 {
			t.Fatalf("order %v: mirror-file pending %d failed %d", order, len(pending), len(failed))
		}
	}
}

func TestPlanVerifyProbesMergesEquivalentReads(t *testing.T) {
	mappings := []repositoryMapping{{
		Source: "quay.io/a",
		Dest:   "mirror.example.com/a",
	}}
	mapped := &imageapi.ImageStream{Spec: imageapi.ImageStreamSpec{Tags: []imageapi.TagReference{
		dockerTag("one", "quay.io/a/one@"+testDigestA),
		dockerTag("two", "quay.io/a/two@"+testDigestA),
	}}}
	probes, err := planVerifyProbes(mapped, "", mappings)
	if err != nil {
		t.Fatal(err)
	}
	if len(probes) != 1 || probes[0].label != "one, two" || !probes[0].located {
		t.Fatalf("mapped probes %+v", probes)
	}

	unmapped := &imageapi.ImageStream{Spec: imageapi.ImageStreamSpec{Tags: []imageapi.TagReference{
		dockerTag("one", "quay.io/b/image@"+testDigestA),
		dockerTag("two", "quay.io/b/image@"+testDigestA),
	}}}
	probes, err = planVerifyProbes(unmapped, "", mappings)
	if err != nil {
		t.Fatal(err)
	}
	if len(probes) != 1 || probes[0].label != "one, two" || probes[0].located {
		t.Fatalf("unmapped probes %+v", probes)
	}
	_, failed := applyUnmappedMappingFailures(probes, true)
	if len(failed) != 1 {
		t.Fatalf("failed %+v", failed)
	}
}

func TestPlanVerifyProbesMergesAlreadyMirroredDestination(t *testing.T) {
	orders := [][]string{
		{"already", "other"},
		{"other", "already"},
	}
	specs := map[string]string{
		"already": "registry.example.com/ocp4/openshift4@" + testDigestA,
		"other":   "quay.io/foo/image@" + testDigestA,
	}
	for _, order := range orders {
		is := &imageapi.ImageStream{Spec: imageapi.ImageStreamSpec{Tags: []imageapi.TagReference{
			dockerTag(order[0], specs[order[0]]),
			dockerTag(order[1], specs[order[1]]),
		}}}
		probes, err := planVerifyProbes(is, "registry.example.com/ocp4/openshift4", nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(probes) != 1 || probes[0].label != order[0]+", "+order[1] || !probes[0].located {
			t.Fatalf("order %v: %+v", order, probes)
		}
		if probes[0].ref.Ref.Exact() != "registry.example.com/ocp4/openshift4@"+testDigestA {
			t.Fatalf("order %v: dest %s", order, probes[0].ref.Ref.Exact())
		}
	}
}

func TestMappingOnlyUnmappedRepositoryIsMissing(t *testing.T) {
	is := &imageapi.ImageStream{
		Spec: imageapi.ImageStreamSpec{
			Tags: []imageapi.TagReference{
				dockerTag("mapped", "quay.io/a/image@"+testDigestA),
				dockerTag("other", "quay.io/b/image@"+testDigestB),
			},
		},
	}
	mappings := []repositoryMapping{{
		Source: "quay.io/a",
		Dest:   "mirror.example.com/a",
	}}
	probes, err := planVerifyProbes(is, "", mappings)
	if err != nil {
		t.Fatal(err)
	}
	pending, failed := applyUnmappedMappingFailures(probes, true)
	if len(pending) != 1 || pending[0].label != "mapped" || !pending[0].located {
		t.Fatalf("pending %+v", pending)
	}
	if pending[0].ref.Ref.Exact() != "mirror.example.com/a@"+testDigestA {
		t.Fatalf("mapped ref %s", pending[0].ref.Ref.Exact())
	}
	if len(failed) != 1 || failed[0].err == nil || failed[0].label != "other" {
		t.Fatalf("failed %+v", failed)
	}
	if failed[0].err.Error() != "no mapping for repository quay.io/b/image" {
		t.Fatalf("error %v", failed[0].err)
	}
	results := append(failed, verifyResult{verifyProbe: pending[0]})
	missing, lines := formatVerifyResults(results, "")
	if missing != 1 {
		t.Fatalf("missing %d", missing)
	}
	if lines[0] != "PASS  mapped  "+testDigestA {
		t.Fatalf("line %q", lines[0])
	}
	if lines[1] != "FAIL  other  "+testDigestB+"  no mapping for repository quay.io/b/image" {
		t.Fatalf("line %q", lines[1])
	}
	if lines[2] != "1 present, 1 missing." {
		t.Fatalf("summary %q", lines[2])
	}

	// --to gives the unmapped repository a mirror location.
	withTo, err := planVerifyProbes(is, "registry.example.com/ocp4/openshift4", mappings)
	if err != nil {
		t.Fatal(err)
	}
	pending, failed = applyUnmappedMappingFailures(withTo, false)
	if len(failed) != 0 || len(pending) != 2 {
		t.Fatalf("pending %d failed %d", len(pending), len(failed))
	}
	for _, probe := range pending {
		if !probe.located {
			t.Fatalf("%s was not located", probe.label)
		}
	}

	// An IDMS or ICSP file may still resolve a repository the mapping missed.
	pending, failed = applyUnmappedMappingFailures(probes, false)
	if len(failed) != 0 || len(pending) != 2 {
		t.Fatalf("mirror-file mode pending %d failed %d", len(pending), len(failed))
	}
}

func TestMappingOnlyMode(t *testing.T) {
	mappings := []repositoryMapping{{Source: "quay.io/a", Dest: "mirror.example.com/a"}}
	if !(&VerifyOptions{mappings: mappings}).mappingOnly() {
		t.Fatal("expected mapping-only mode")
	}
	if (&VerifyOptions{To: "mirror.example.com/ocp", mappings: mappings}).mappingOnly() {
		t.Fatal("expected --to to leave mapping-only mode")
	}
	if (&VerifyOptions{IDMSFile: "idms.yaml", mappings: mappings}).mappingOnly() {
		t.Fatal("expected --idms-file to leave mapping-only mode")
	}
	if (&VerifyOptions{ICSPFile: "icsp.yaml", mappings: mappings}).mappingOnly() {
		t.Fatal("expected --icsp-file to leave mapping-only mode")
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

func TestVerifyRegistryContextsSeparateDirectReads(t *testing.T) {
	base := registryclient.NewContext(nil, nil)
	base.Retries = 3
	// Loading the release image attaches a strategy to the shared context.
	base.Alternates = strategy.NewIDMSExplicitStrategy("already-set.yaml")

	direct, mirrored := verifyRegistryContexts(base, "idms.yaml", "")
	if direct == mirrored || direct == base || mirrored == base {
		t.Fatal("expected distinct clients")
	}
	if direct.Alternates != nil {
		t.Fatal("rewritten pull specs must be read without an alternate strategy")
	}
	if _, ok := mirrored.Alternates.(mirrorOnlyStrategy); !ok {
		t.Fatalf("mirrored strategy type %T", mirrored.Alternates)
	}
	if direct.Retries != 3 || mirrored.Retries != 3 {
		t.Fatalf("direct retries %d, mirrored retries %d", direct.Retries, mirrored.Retries)
	}

	direct, mirrored = verifyRegistryContexts(base, "", "")
	if mirrored != direct {
		t.Fatal("expected one client when no mirror file is set")
	}
	if direct.Alternates != nil {
		t.Fatal("expected no alternate strategy")
	}
}

func TestMirrorsOnlyDropsUpstreamRepository(t *testing.T) {
	locator := mustParse(t, "docker.io/library/busybox@"+testDigestA)
	mirror := mustParse(t, "mirror.example.com/busybox")
	// The explicit strategy stores the source with Docker Hub rewritten to the v2 registry.
	source := mustParse(t, "registry-1.docker.io/library/busybox")

	got, err := mirrorsOnly(locator, []imagereference.DockerImageReference{mirror, source})
	if err != nil {
		t.Fatal(err)
	}
	if refs := refExact(got); len(refs) != 1 || refs[0] != "mirror.example.com/busybox" {
		t.Fatalf("got %v", refs)
	}

	_, err = mirrorsOnly(locator, []imagereference.DockerImageReference{source})
	if err == nil {
		t.Fatal("expected an error when the only location is the upstream repository")
	}
}

func TestMirrorOnlyStrategyOmitsIDMSUpstream(t *testing.T) {
	path := writeTempFile(t, "idms.yaml", `
apiVersion: config.openshift.io/v1
kind: ImageDigestMirrorSet
metadata:
  name: example
spec:
  imageDigestMirrors:
  - mirrors:
    - mirror.example.com/ocp/release
    - mirror.example.net/ocp/release
    source: quay.io/openshift-release-dev/ocp-v4.0-art-dev
    mirrorSourcePolicy: AllowContactingSource
`)
	image := mustParse(t, "quay.io/openshift-release-dev/ocp-v4.0-art-dev@"+testDigestA)
	inner := strategy.NewIDMSExplicitStrategy(path)

	withSource, err := inner.FirstRequest(context.Background(), image)
	if err != nil {
		t.Fatal(err)
	}
	if refs := refExact(withSource); !containsExact(refs, "quay.io/openshift-release-dev/ocp-v4.0-art-dev") {
		t.Fatalf("explicit strategy = %v, want the upstream repository included", refs)
	}

	wrapped := mirrorOnlyStrategy{inner: strategy.NewIDMSExplicitStrategy(path)}
	mirrors, err := wrapped.FirstRequest(context.Background(), image)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"mirror.example.com/ocp/release", "mirror.example.net/ocp/release"}
	if refs := refExact(mirrors); strings.Join(refs, ",") != strings.Join(want, ",") {
		t.Fatalf("got %v, want %v", refs, want)
	}

	// OnFailure returns the cached list, which still contains the upstream repository.
	again, err := wrapped.OnFailure(context.Background(), image)
	if err != nil {
		t.Fatal(err)
	}
	if refs := refExact(again); strings.Join(refs, ",") != strings.Join(want, ",") {
		t.Fatalf("OnFailure got %v, want %v", refs, want)
	}
}

func TestMirrorOnlyStrategyOmitsICSPUpstream(t *testing.T) {
	path := writeTempFile(t, "icsp.yaml", `
apiVersion: operator.openshift.io/v1alpha1
kind: ImageContentSourcePolicy
metadata:
  name: example
spec:
  repositoryDigestMirrors:
  - mirrors:
    - mirror.example.com/ocp/release
    source: quay.io/openshift-release-dev/ocp-v4.0-art-dev
`)
	image := mustParse(t, "quay.io/openshift-release-dev/ocp-v4.0-art-dev@"+testDigestA)
	wrapped := mirrorOnlyStrategy{inner: strategy.NewICSPExplicitStrategy(path)}
	mirrors, err := wrapped.FirstRequest(context.Background(), image)
	if err != nil {
		t.Fatal(err)
	}
	if refs := refExact(mirrors); len(refs) != 1 || refs[0] != "mirror.example.com/ocp/release" {
		t.Fatalf("got %v", refs)
	}
}

func mustParse(t *testing.T, spec string) imagereference.DockerImageReference {
	t.Helper()
	ref, err := imagereference.Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

func writeTempFile(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(strings.TrimSpace(body)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func refExact(refs []imagereference.DockerImageReference) []string {
	out := make([]string, len(refs))
	for i, ref := range refs {
		out[i] = ref.Exact()
	}
	return out
}

func containsExact(refs []string, want string) bool {
	for _, ref := range refs {
		if ref == want {
			return true
		}
	}
	return false
}

func dockerTag(name, pullspec string) imageapi.TagReference {
	return imageapi.TagReference{
		Name: name,
		From: &corev1.ObjectReference{Kind: "DockerImage", Name: pullspec},
	}
}

type errString string

func (e errString) Error() string { return string(e) }
