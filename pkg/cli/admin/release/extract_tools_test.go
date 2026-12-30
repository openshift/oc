package release

import (
	"bytes"
	"testing"

	"github.com/google/go-cmp/cmp"

	configv1 "github.com/openshift/api/config/v1"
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
