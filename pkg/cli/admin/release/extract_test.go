package release

import (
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
