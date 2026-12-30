package release

import (
	"sync"
	"testing"

	"github.com/openshift/api/image/docker10"
	"github.com/openshift/library-go/pkg/image/dockerv1client"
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
