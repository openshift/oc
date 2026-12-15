package inspect

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestSanitizeFilePath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		out  string
	}{
		{
			name: "colon in clusterrolebinding name",
			in:   "test/cluster-scoped-resources/rbac.authorization.k8s.io/clusterrolebindings/system:controller:ttl-controller.yaml",
			out:  "test/cluster-scoped-resources/rbac.authorization.k8s.io/clusterrolebindings/system_controller_ttl-controller.yaml",
		},
		{
			name: "safe name is unchanged",
			in:   "test/namespaces/openshift-console/core/pods/console.yaml",
			out:  "test/namespaces/openshift-console/core/pods/console.yaml",
		},
		{
			name: "basename only",
			in:   "system:controller:ttl-controller.yaml",
			out:  "system_controller_ttl-controller.yaml",
		},
		{
			name: "windows separators and drive prefix stay intact",
			in:   `C:\inspect\clusterrolebindings\system:admin.yaml`,
			out:  `C:\inspect\clusterrolebindings\system_admin.yaml`,
		},
		{
			name: "forward-slash drive path",
			in:   "C:/inspect/clusterrolebindings/system:admin.yaml",
			out:  "C:/inspect/clusterrolebindings/system_admin.yaml",
		},
		{
			name: "other characters Windows rejects",
			in:   "dir/a<b>c\"d|e?f*g.yaml",
			out:  "dir/a_b_c_d_e_f_g.yaml",
		},
		{
			name: "control character",
			in:   "dir/a\nb.yaml",
			out:  "dir/a_b.yaml",
		},
		{
			name: "trailing dot and space",
			in:   "dir/name. ",
			out:  "dir/name",
		},
		{
			name: "name that is only illegal characters",
			in:   "dir/:::",
			out:  "dir/___",
		},
		{
			name: "empty basename",
			in:   "dir/",
			out:  "dir/_",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := sanitizeFilePath(test.in)
			if got != test.out {
				t.Errorf("sanitizeFilePath(%q) = %q, want %q", test.in, got, test.out)
			}
		})
	}
}

// Regression test for https://github.com/openshift/oc/issues/2454.
// ClusterRoleBinding names such as system:controller:ttl-controller are valid
// Kubernetes names, but Windows cannot create a file that contains ':'.
func TestWriteReplacesWindowsIllegalCharacters(t *testing.T) {
	dir := t.TempDir()
	original := filepath.Join(dir, "system:controller:ttl-controller.yaml")
	const contents = "kind: ClusterRoleBinding\n"

	writer := &simpleFileWriter{}
	if err := writer.Write(context.Background(), original, &TextWriterSource{Text: contents}); err != nil {
		t.Fatalf("Write returned error: %v", err)
	}

	wantPath := filepath.Join(dir, "system_controller_ttl-controller.yaml")
	got, err := os.ReadFile(wantPath)
	if err != nil {
		t.Fatalf("reading sanitized file: %v", err)
	}
	if string(got) != contents {
		t.Fatalf("sanitized file contents = %q, want %q", got, contents)
	}
	if _, err := os.Stat(original); !os.IsNotExist(err) {
		t.Fatalf("file with ':' in the name should not be created, stat err = %v", err)
	}
}
