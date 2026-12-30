package release

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/blang/semver"
	"github.com/google/go-cmp/cmp"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	configv1 "github.com/openshift/api/config/v1"
	"github.com/openshift/library-go/pkg/manifest"
)

func Test_copyAndReplace(t *testing.T) {
	buffer := 4
	tests := []struct {
		name         string
		input        string
		replacements []replacement
		expected     string
		error        string
	}{
		{
			name:  "buffer too small",
			input: "1234",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aaaaa"),
					value:  "A",
				},
			},
			error: "the buffer size must be greater than 5 bytes to find rep-A",
		},
		{
			name:     "buffer too large",
			input:    "123",
			expected: "123",
		},
		{
			name:  "value too large",
			input: "1234",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "AA",
				},
			},
			error: "the rep-A value has 2 bytes, but the maximum replacement length is 1",
		},
		{
			name:     "A beginning of file",
			input:    "aa345678",
			expected: "A\x00345678",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
		},
		{
			name:     "A end of buffer",
			input:    "12aa5678",
			expected: "12A\x005678",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
		},
		{
			name:     "A cross buffer",
			input:    "123aa678",
			expected: "123A\x00678",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
		},
		{
			name:     "A beginning of buffer",
			input:    "1234aa78",
			expected: "1234A\x0078",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
		},
		{
			name:     "A end of file",
			input:    "123456aa",
			expected: "123456A\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
		},
		{
			name:     "A buffer too large",
			input:    "12345aa",
			expected: "12345A\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
		},
		{
			name:     "AB beginning of file",
			input:    "aabb5678",
			expected: "A\x00B\x005678",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
		},
		{
			name:     "BA beginning of file",
			input:    "bbaa5678",
			expected: "B\x00A\x005678",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
		},
		{
			name:     "AB end of buffer",
			input:    "1234aabb",
			expected: "1234A\x00B\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
		},
		{
			name:     "AB cross buffer",
			input:    "123aa6bb",
			expected: "123A\x006B\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
		},
		{
			name:     "AB end of file",
			input:    "1234aabb",
			expected: "1234A\x00B\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
		},
		{
			name:     "BA end of file",
			input:    "1234bbaa",
			expected: "1234B\x00A\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
		},
		{
			name:  "unmatched marker returns error",
			input: "1234",
			// The bytes are still streamed to w, but the caller discards the
			// partial file because copyAndReplace returns an error.
			expected: "1234",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
			},
			error: "unable to make all expected replacements in test; remaining: rep-A",
		},
		{
			name:     "partially unmatched marker returns error",
			input:    "1234bb",
			expected: "1234B\x00",
			replacements: []replacement{
				{
					name:   "rep-A",
					marker: []byte("aa"),
					value:  "A",
				},
				{
					name:   "rep-B",
					marker: []byte("bb"),
					value:  "B",
				},
			},
			error: "unable to make all expected replacements in test; remaining: rep-A",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := bytes.NewReader([]byte(tt.input))
			w := &bytes.Buffer{}
			err := copyAndReplace(w, r, buffer, tt.replacements, "test")
			if (err == nil && tt.error != "") || (err != nil && err.Error() != tt.error) {
				t.Fatalf("unexpected error: %v != %v", err, tt.error)
			}
			actual := w.String()
			if actual != tt.expected {
				t.Fatalf("unexpected response body: %q != %q", actual, tt.expected)
			}
		})
	}
}

func Test_sameMinorVersion(t *testing.T) {
	tests := []struct {
		name     string
		a        string
		b        string
		expected bool
	}{
		{
			name:     "identical versions",
			a:        "4.14.0",
			b:        "4.14.0",
			expected: true,
		},
		{
			name:     "same minor, different patch",
			a:        "4.14.0",
			b:        "4.14.12",
			expected: true,
		},
		{
			name:     "same minor, pre-release on one side",
			a:        "4.14.0-rc.0",
			b:        "4.14.5",
			expected: true,
		},
		{
			name:     "same minor, leading v tolerated",
			a:        "v4.21.0",
			b:        "4.21.3",
			expected: true,
		},
		{
			name:     "different minor",
			a:        "4.13.12",
			b:        "4.14.0",
			expected: false,
		},
		{
			name:     "different major",
			a:        "4.19.0",
			b:        "5.19.0",
			expected: false,
		},
		{
			name:     "unparseable first version",
			a:        "unknown",
			b:        "4.14.0",
			expected: false,
		},
		{
			name:     "unparseable second version",
			a:        "4.14.0",
			b:        "",
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if actual := sameMinorVersion(tt.a, tt.b); actual != tt.expected {
				t.Errorf("sameMinorVersion(%q, %q) = %t, expected %t", tt.a, tt.b, actual, tt.expected)
			}
		})
	}
}

func Test_capabilitySetMayDifferMessages(t *testing.T) {
	tests := []struct {
		name          string
		capabilities  *configv1.ClusterVersionCapabilitiesSpec
		source        string
		sourceVersion string
		targetVersion string
		expected      []string
	}{
		{
			name:          "same minor version, nothing may differ",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySetCurrent},
			source:        "this 'oc'",
			sourceVersion: "4.14.1",
			targetVersion: "4.14.3",
			expected:      nil,
		},
		{
			name:          "different minor version with a vCurrent baseline",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySetCurrent},
			source:        "this 'oc'",
			sourceVersion: "4.13.12",
			targetVersion: "4.14.0",
			expected: []string{
				"Because the 4.14.0 release being extracted is not the same minor version as this 'oc' (4.13.12), the actual vCurrent capability set may differ.",
				"Because the 4.14.0 release being extracted is not the same minor version as this 'oc' (4.13.12), the known capability set may differ.",
			},
		},
		{
			name:          "different minor version with a pinned baseline",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySet4_13},
			source:        "the connected cluster",
			sourceVersion: "4.13.12",
			targetVersion: "4.14.0",
			expected: []string{
				"Because the 4.14.0 release being extracted is not the same minor version as the connected cluster (4.13.12), the known capability set may differ.",
			},
		},
		{
			name:          "unset capabilities default to the vCurrent baseline",
			capabilities:  nil,
			source:        "the connected cluster",
			sourceVersion: "4.13.12",
			targetVersion: "4.14.0",
			expected: []string{
				"Because the 4.14.0 release being extracted is not the same minor version as the connected cluster (4.13.12), the actual vCurrent capability set may differ.",
				"Because the 4.14.0 release being extracted is not the same minor version as the connected cluster (4.13.12), the known capability set may differ.",
			},
		},
		{
			name:          "unset baseline defaults to vCurrent",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{},
			source:        "the connected cluster",
			sourceVersion: "4.13.12",
			targetVersion: "4.14.0",
			expected: []string{
				"Because the 4.14.0 release being extracted is not the same minor version as the connected cluster (4.13.12), the actual vCurrent capability set may differ.",
				"Because the 4.14.0 release being extracted is not the same minor version as the connected cluster (4.13.12), the known capability set may differ.",
			},
		},
		{
			name:          "unknown target version",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySetNone},
			source:        "this 'oc'",
			sourceVersion: "4.21.0",
			targetVersion: "",
			expected: []string{
				"Because the version of the release being extracted is unknown, and it may not be the same minor version as this 'oc' (4.21.0), the known capability set may differ.",
			},
		},
		{
			name:          "unknown source version",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySetNone},
			source:        "this 'oc'",
			sourceVersion: "unknown",
			targetVersion: "4.14.0",
			expected: []string{
				"Because the version of this 'oc' cannot be determined, and the 4.14.0 release being extracted may not be the same minor version, the known capability set may differ.",
			},
		},
		{
			name:          "unparseable nonempty target version",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySetNone},
			source:        "this 'oc'",
			sourceVersion: "4.21.0",
			targetVersion: "custom-release",
			expected: []string{
				"Because the version of the release being extracted (\"custom-release\") cannot be parsed, and it may not be the same minor version as this 'oc' (4.21.0), the known capability set may differ.",
			},
		},
		{
			name:          "unparseable versions on both sides",
			capabilities:  &configv1.ClusterVersionCapabilitiesSpec{BaselineCapabilitySet: configv1.ClusterVersionCapabilitySetNone},
			source:        "this 'oc'",
			sourceVersion: "unknown",
			targetVersion: "custom-release",
			expected: []string{
				"Because the version of this 'oc' cannot be determined, and the custom-release release being extracted may not be the same minor version, the known capability set may differ.",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := capabilitySetMayDifferMessages(tt.capabilities, tt.source, tt.sourceVersion, tt.targetVersion)
			if diff := cmp.Diff(tt.expected, actual); diff != "" {
				t.Errorf("unexpected messages (-expected +actual):\n%s", diff)
			}
		})
	}
}

// testConfigMap returns a ConfigMap to be used as a payload manifest. Manifest inclusion
// only looks at the annotations and the resource identity, so any kind will do.
func testConfigMap(name string, annotations map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   "openshift-test",
			Annotations: annotations,
		},
	}
}

// testPayloadFiles returns the files of a release payload reporting the given version and
// holding one manifest per object.
func testPayloadFiles(t *testing.T, version string, objects ...*corev1.ConfigMap) []extractedFile {
	t.Helper()

	files := []extractedFile{{
		name:    "release-metadata",
		rawData: []byte(fmt.Sprintf(`{"version": %q}`, version)),
	}}

	for _, object := range objects {
		raw, err := json.Marshal(object)
		if err != nil {
			t.Fatalf("failed to marshal %s: %v", object.Name, err)
		}
		manifests, err := manifest.ParseManifests(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("failed to parse the manifest of %s: %v", object.Name, err)
		}
		files = append(files, extractedFile{
			name:      fmt.Sprintf("0000_50_%s.json", object.Name),
			manifests: manifests,
		})
	}

	return files
}

// fakePayloadFetcher serves payloads by image, and records what it was asked for.
type fakePayloadFetcher struct {
	payloads  map[string][]extractedFile
	err       error
	requested []string
}

func (f *fakePayloadFetcher) ReleasePayloadFiles(image string) ([]extractedFile, error) {
	f.requested = append(f.requested, image)
	if f.err != nil {
		return nil, f.err
	}
	payload, ok := f.payloads[image]
	if !ok {
		return nil, fmt.Errorf("no payload for %s", image)
	}
	return payload, nil
}

func Test_releaseMetadataVersion(t *testing.T) {
	tests := []struct {
		name     string
		files    []extractedFile
		expected semver.Version
		error    string
	}{
		{
			name:     "version reported by the payload",
			files:    []extractedFile{{name: "release-metadata", rawData: []byte(`{"version": "4.14.0-rc.0"}`)}},
			expected: semver.MustParse("4.14.0-rc.0"),
		},
		{
			name:  "payload without release metadata",
			files: []extractedFile{{name: "0000_50_test.yaml"}},
			error: "release metadata version is empty",
		},
		{
			name:  "release metadata that is not JSON",
			files: []extractedFile{{name: "release-metadata", rawData: []byte("not JSON")}},
			error: "unable to load release metadata from release payload: invalid character 'o' in literal null (expecting 'u')",
		},
		{
			name:  "release metadata without a version",
			files: []extractedFile{{name: "release-metadata", rawData: []byte(`{"kind": "cincinnati-metadata-v0"}`)}},
			error: "release metadata version is empty",
		},
		{
			name:  "version that is not semantic",
			files: []extractedFile{{name: "release-metadata", rawData: []byte(`{"version": "4.14"}`)}},
			error: "failed to parse release metadata version 4.14: No Major.Minor.Patch elements found",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual, err := releaseMetadataVersion(tt.files)
			if (err == nil) != (tt.error == "") || (err != nil && err.Error() != tt.error) {
				t.Fatalf("unexpected error: %v != %q", err, tt.error)
			}
			if err != nil {
				return
			}
			if diff := cmp.Diff(tt.expected.String(), actual.String()); diff != "" {
				t.Errorf("unexpected version (-expected +actual):\n%s", diff)
			}
		})
	}
}

func Test_addImplicitlyEnabledCapabilities(t *testing.T) {
	const (
		currentImage  = "quay.io/openshift-release-dev/ocp-release@sha256:current"
		imageRegistry = configv1.ClusterVersionCapability("ImageRegistry")
		profile       = "self-managed-high-availability"
		otherProfile  = "ibm-cloud-managed"
	)

	// A manifest is reconciled only if it is annotated for the cluster's profile, so every
	// fixture carries one, and the capability annotation is what varies between releases.
	inProfile := func(capabilities ...configv1.ClusterVersionCapability) map[string]string {
		annotations := map[string]string{fmt.Sprintf("include.release.openshift.io/%s", profile): "true"}
		for _, capability := range capabilities {
			annotations[manifest.CapabilityAnnotation] = string(capability)
		}
		return annotations
	}
	outOfProfile := func(capabilities ...configv1.ClusterVersionCapability) map[string]string {
		annotations := map[string]string{fmt.Sprintf("include.release.openshift.io/%s", otherProfile): "true"}
		for _, capability := range capabilities {
			annotations[manifest.CapabilityAnnotation] = string(capability)
		}
		return annotations
	}

	tests := []struct {
		name            string
		capabilities    *configv1.ClusterVersionCapabilitiesStatus
		profile         *string
		updateFiles     []extractedFile
		currentVersion  string
		currentImage    string
		fetcher         *fakePayloadFetcher
		expected        *configv1.ClusterVersionCapabilitiesStatus
		expectedFetches []string
		error           string
	}{
		{
			name: "a manifest the cluster reconciles joins a capability in the newer release",
			capabilities: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0", testConfigMap("registry", inProfile(imageRegistry))),
			currentVersion: "4.13.12",
			currentImage:   currentImage,
			fetcher: &fakePayloadFetcher{payloads: map[string][]extractedFile{
				currentImage: testPayloadFiles(t, "4.13.12", testConfigMap("registry", inProfile())),
			}},
			expected: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole, imageRegistry},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole, imageRegistry},
			},
			expectedFetches: []string{currentImage},
		},
		{
			name: "a manifest that already belonged to an enabled capability",
			capabilities: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0", testConfigMap("console", inProfile(configv1.ClusterVersionCapabilityConsole))),
			currentVersion: "4.13.12",
			currentImage:   currentImage,
			fetcher: &fakePayloadFetcher{payloads: map[string][]extractedFile{
				currentImage: testPayloadFiles(t, "4.13.12", testConfigMap("console", inProfile(configv1.ClusterVersionCapabilityConsole))),
			}},
			expected: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			expectedFetches: []string{currentImage},
		},
		{
			name: "a manifest the cluster does not reconcile is not considered",
			capabilities: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0", testConfigMap("registry", inProfile(imageRegistry))),
			currentVersion: "4.13.12",
			currentImage:   currentImage,
			fetcher: &fakePayloadFetcher{payloads: map[string][]extractedFile{
				currentImage: testPayloadFiles(t, "4.13.12", testConfigMap("registry", inProfile(imageRegistry))),
			}},
			expected: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			expectedFetches: []string{currentImage},
		},
		{
			name: "a manifest outside the cluster profile does not enable a capability",
			capabilities: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0", testConfigMap("registry", outOfProfile(imageRegistry))),
			currentVersion: "4.13.12",
			currentImage:   currentImage,
			fetcher: &fakePayloadFetcher{payloads: map[string][]extractedFile{
				currentImage: testPayloadFiles(t, "4.13.12", testConfigMap("registry", outOfProfile())),
			}},
			expected: &configv1.ClusterVersionCapabilitiesStatus{
				EnabledCapabilities: []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
				KnownCapabilities:   []configv1.ClusterVersionCapability{configv1.ClusterVersionCapabilityConsole},
			},
			expectedFetches: []string{currentImage},
		},
		{
			name:           "the cluster already runs the release being extracted",
			capabilities:   &configv1.ClusterVersionCapabilitiesStatus{},
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0", testConfigMap("registry", inProfile(imageRegistry))),
			currentVersion: "4.14.0",
			currentImage:   currentImage,
			fetcher:        &fakePayloadFetcher{},
			expected:       &configv1.ClusterVersionCapabilitiesStatus{},
		},
		{
			name:           "the cluster reports no capabilities",
			capabilities:   nil,
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0"),
			currentVersion: "4.13.12",
			currentImage:   currentImage,
			fetcher:        &fakePayloadFetcher{},
			error:          "the cluster does not report ClusterVersion status.capabilities",
		},
		{
			name:           "the cluster reports no desired image",
			capabilities:   &configv1.ClusterVersionCapabilitiesStatus{},
			profile:        ptr.To(profile),
			updateFiles:    testPayloadFiles(t, "4.14.0"),
			currentVersion: "4.13.12",
			currentImage:   "",
			fetcher:        &fakePayloadFetcher{},
			error:          "the cluster does not report ClusterVersion status.desired.image",
		},
		{
			name:           "the extracted payload does not report its version",
			capabilities:   &configv1.ClusterVersionCapabilitiesStatus{},
			profile:        ptr.To(profile),
			updateFiles:    nil,
			currentVersion: "4.13.12",
			currentImage:   currentImage,
			fetcher:        &fakePayloadFetcher{},
			error:          "unable to determine the version of the release being extracted: release metadata version is empty",
		},
		{
			name:            "the payload of the running release cannot be read",
			capabilities:    &configv1.ClusterVersionCapabilitiesStatus{},
			profile:         ptr.To(profile),
			updateFiles:     testPayloadFiles(t, "4.14.0"),
			currentVersion:  "4.13.12",
			currentImage:    currentImage,
			fetcher:         &fakePayloadFetcher{err: fmt.Errorf("unauthorized")},
			expectedFetches: []string{currentImage},
			error:           fmt.Sprintf("unable to read the payload of the release the cluster is running, %s: unauthorized", currentImage),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := &manifest.InclusionConfiguration{Capabilities: tt.capabilities, Profile: tt.profile}
			err := addImplicitlyEnabledCapabilities(config, tt.updateFiles, tt.currentVersion, tt.currentImage, tt.fetcher)
			if (err == nil) != (tt.error == "") || (err != nil && err.Error() != tt.error) {
				t.Fatalf("unexpected error: %v != %q", err, tt.error)
			}
			if diff := cmp.Diff(tt.expectedFetches, tt.fetcher.requested); diff != "" {
				t.Errorf("unexpected payload fetches (-expected +actual):\n%s", diff)
			}
			if tt.error != "" {
				return
			}
			if diff := cmp.Diff(tt.expected, tt.capabilities); diff != "" {
				t.Errorf("unexpected capabilities (-expected +actual):\n%s", diff)
			}
		})
	}
}
