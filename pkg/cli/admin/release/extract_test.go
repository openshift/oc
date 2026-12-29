package release

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-cmp/cmp"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/openshift/api/image/docker10"
	imagev1 "github.com/openshift/api/image/v1"
	"github.com/openshift/library-go/pkg/image/dockerv1client"
	"github.com/openshift/oc/pkg/cli/image/extract"
)

func Test_releaseVersionFromImageConfig(t *testing.T) {
	tests := []struct {
		name     string
		config   *dockerv1client.DockerImageConfig
		expected string
	}{
		{
			name:     "no image configuration",
			config:   nil,
			expected: "",
		},
		{
			name:     "image configuration without a container configuration",
			config:   &dockerv1client.DockerImageConfig{},
			expected: "",
		},
		{
			name: "container configuration without labels",
			config: &dockerv1client.DockerImageConfig{
				Config: &docker10.DockerConfig{},
			},
			expected: "",
		},
		{
			name: "container configuration without the release label",
			config: &dockerv1client.DockerImageConfig{
				Config: &docker10.DockerConfig{
					Labels: map[string]string{"io.openshift.build.commit.id": "abc123"},
				},
			},
			expected: "",
		},
		{
			name: "container configuration with the release label",
			config: &dockerv1client.DockerImageConfig{
				Config: &docker10.DockerConfig{
					Labels: map[string]string{annotationReleaseVersion: "4.14.0-rc.0"},
				},
			},
			expected: "4.14.0-rc.0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if actual := releaseVersionFromImageConfig(tt.config); actual != tt.expected {
				t.Errorf("releaseVersionFromImageConfig() = %q, expected %q", actual, tt.expected)
			}
		})
	}
}

func Test_payloadFileCollector_TarEntryCallback(t *testing.T) {
	imageReferences := &imagev1.ImageStream{
		TypeMeta:   metav1.TypeMeta{APIVersion: "image.openshift.io/v1", Kind: "ImageStream"},
		ObjectMeta: metav1.ObjectMeta{Name: "4.14.0"},
	}
	imageReferencesData, err := json.Marshal(imageReferences)
	if err != nil {
		t.Fatalf("failed to marshal image-references: %v", err)
	}

	notAnImageStream, err := json.Marshal(&imagev1.ImageStream{
		TypeMeta: metav1.TypeMeta{APIVersion: "image.openshift.io/v1", Kind: "ConfigMap"},
	})
	if err != nil {
		t.Fatalf("failed to marshal image-references: %v", err)
	}

	manifestData, err := json.Marshal(testConfigMap("registry", map[string]string{"capability.openshift.io/name": "ImageRegistry"}))
	if err != nil {
		t.Fatalf("failed to marshal the manifest: %v", err)
	}

	type entry struct {
		name string
		data []byte
	}

	tests := []struct {
		name                    string
		entries                 []entry
		expectedFiles           []string
		expectedManifestCount   int
		expectedImageReferences *imagev1.ImageStream
		expectedErrs            []string
		error                   string
	}{
		{
			name: "a payload with image-references, release metadata and a manifest",
			entries: []entry{
				{name: "image-references", data: imageReferencesData},
				{name: "release-metadata", data: []byte(`{"version": "4.14.0"}`)},
				{name: "0000_50_registry.json", data: manifestData},
			},
			expectedFiles:           []string{"image-references", "release-metadata", "0000_50_registry.json"},
			expectedManifestCount:   1,
			expectedImageReferences: imageReferences,
		},
		{
			name: "entries that are not manifests are skipped",
			entries: []entry{
				{name: "release-metadata", data: []byte(`{"version": "4.14.0"}`)},
				{name: "LICENSE", data: []byte("not a manifest")},
				{name: "notes.txt", data: []byte("not a manifest")},
			},
			expectedFiles: []string{"release-metadata"},
		},
		{
			name: "an unparseable manifest is collected as an error and the rest is kept",
			entries: []entry{
				{name: "0000_10_broken.yaml", data: []byte("\tnot: yaml")},
				{name: "0000_50_registry.json", data: manifestData},
			},
			expectedFiles:         []string{"0000_50_registry.json"},
			expectedManifestCount: 1,
			expectedErrs:          []string{"error parsing 0000_10_broken.yaml"},
		},
		{
			name:    "image-references that is not an ImageStream",
			entries: []entry{{name: "image-references", data: notAnImageStream}},
			error:   `unrecognized image-references in release payload: kind "ConfigMap" is not ImageStream`,
		},
		{
			name:    "image-references that is not JSON",
			entries: []entry{{name: "image-references", data: []byte("not JSON")}},
			error:   "unable to load image-references from release payload: invalid character 'o' in literal null (expecting 'u')",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			collector := &payloadFileCollector{}

			var err error
			for _, e := range tt.entries {
				header := &tar.Header{Name: e.name, Size: int64(len(e.data))}
				var cont bool
				cont, err = collector.TarEntryCallback(header, extract.LayerInfo{}, bytes.NewReader(e.data))
				if err != nil {
					break
				}
				if !cont {
					t.Fatalf("collecting %s asked for the walk to stop", e.name)
				}
			}
			if (err == nil) != (tt.error == "") || (err != nil && err.Error() != tt.error) {
				t.Fatalf("unexpected error: %v != %q", err, tt.error)
			}
			if tt.error != "" {
				return
			}

			var files []string
			manifestCount := 0
			for _, file := range collector.files {
				files = append(files, file.name)
				manifestCount += len(file.manifests)
			}
			if diff := cmp.Diff(tt.expectedFiles, files); diff != "" {
				t.Errorf("unexpected files (-expected +actual):\n%s", diff)
			}
			if manifestCount != tt.expectedManifestCount {
				t.Errorf("collected %d manifests, expected %d", manifestCount, tt.expectedManifestCount)
			}
			if diff := cmp.Diff(tt.expectedImageReferences, collector.imageReferences); diff != "" {
				t.Errorf("unexpected image references (-expected +actual):\n%s", diff)
			}
			if len(collector.errs) != len(tt.expectedErrs) {
				t.Fatalf("collected %d errors, expected %d: %v", len(collector.errs), len(tt.expectedErrs), collector.errs)
			}
			for i, expected := range tt.expectedErrs {
				if !strings.Contains(collector.errs[i].Error(), expected) {
					t.Errorf("error %d is %q, expected it to contain %q", i, collector.errs[i], expected)
				}
			}
		})
	}
}

func Test_releaseVersionRecorder(t *testing.T) {
	tests := []struct {
		name     string
		record   []string
		expected string
	}{
		{
			name:     "nothing recorded",
			record:   nil,
			expected: "",
		},
		{
			name:     "single version",
			record:   []string{"4.14.0"},
			expected: "4.14.0",
		},
		{
			name:     "the same version recorded twice keeps it",
			record:   []string{"4.14.0", "4.14.0"},
			expected: "4.14.0",
		},
		{
			name:     "the first of two different versions wins",
			record:   []string{"4.14.0", "4.15.0"},
			expected: "4.14.0",
		},
		{
			name:     "the first of three different versions wins",
			record:   []string{"4.14.0", "4.15.0", "4.16.0"},
			expected: "4.14.0",
		},
		{
			name:     "a conflicting later version does not overwrite the first",
			record:   []string{"4.13.0", "4.14.0", "4.13.0"},
			expected: "4.13.0",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var recorder releaseVersionRecorder
			for _, version := range tt.record {
				recorder.Record(version)
			}
			if actual := recorder.Load(); actual != tt.expected {
				t.Errorf("releaseVersionRecorder.Load() = %q, expected %q", actual, tt.expected)
			}
		})
	}
}

// Test_releaseVersionRecorder_Concurrent hammers Record and Load from many goroutines and
// asserts that the version read is always one of the recorded ones. Run with -race to
// check the locking.
func Test_releaseVersionRecorder_Concurrent(t *testing.T) {
	var recorder releaseVersionRecorder
	const workers = 32
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if i%2 == 0 {
				recorder.Record("4.14.0")
			} else {
				recorder.Record("4.15.0")
			}
			if version := recorder.Load(); version != "" && version != "4.14.0" && version != "4.15.0" {
				t.Errorf("releaseVersionRecorder.Load() = %q, expected one of %q, %q, or %q", version, "", "4.14.0", "4.15.0")
			}
		}(i)
	}
	wg.Wait()
	if version := recorder.Load(); version != "4.14.0" && version != "4.15.0" {
		t.Errorf("releaseVersionRecorder.Load() = %q, expected one of %q or %q", version, "4.14.0", "4.15.0")
	}
}
